/** @stack real: route content, the served font asset and notices, and client-side navigation. */

import type { ArtifactUploadResponse } from "../web/src/api/types";
import { ROUTES } from "../web/src/route-data";
import { createIssue, createProject, createProjectDocument, dashboardOrigin } from "./api";
import { documentEditor } from "./editor";
import { withIssuePage } from "./issue-page-option";
import { TYPEFACE, typefaceAddress, typefaceStatuses } from "./issue-page-typeface";
import { reviewedRoutes } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, type Response, test } from "./test";

/** A family name without the quotes Chromium writes around a name that holds a space. */
function unquoted(name: string): string {
  return name.trim().replace(/^(["'])(.*)\1$/s, "$2");
}

/** Whether two family names are one family: compared whole, whatever the case. */
function sameFamily(a: string, b: string): boolean {
  return a.toLowerCase() === b.toLowerCase();
}

/** The families a `font-family` stack names, in its order, each unquoted. A quoted name is read
 *  whole, so a comma inside one does not split it. */
function stackFamilies(stack: string): string[] {
  return (stack.match(/"[^"]*"|'[^']*'|[^,\s][^,]*/g) ?? []).map(unquoted);
}

/** The family of every face of the document's font set, one entry per face, unquoted. A face an
 *  `@font-face` rule declares is in the set whether or not any text has asked for it. */
async function fontSetFamilies(page: Page): Promise<string[]> {
  const families = await page.evaluate(() => [...document.fonts].map((face) => face.family));
  return families.map(unquoted);
}

function expectInter(stack: string, where: string): void {
  expect(stackFamilies(stack)[0]?.toLowerCase(), `${where} draws in \`${stack}\``).toBe(
    TYPEFACE.toLowerCase()
  );
}
/** The computed `font-family` stack one element draws in. */
function stackOf(element: Locator): Promise<string> {
  return element.evaluate((node) => getComputedStyle(node).fontFamily);
}

/** The `--font-sans` custom property as `html` computes it. */
function rootFontSans(page: Page): Promise<string> {
  return page
    .locator("html")
    .evaluate((node) => getComputedStyle(node).getPropertyValue("--font-sans"));
}

test("the Inbox uses the shipped typeface @phone", async ({ page }) => {
  await page.goto("/");
  await expect(page.locator("main").getByText("Nothing needs you")).toBeVisible();
  expectInter(await stackOf(page.locator("body")), "inbox (/)");
});

test("every route uses the shipped typeface", async ({ page }) => {
  test.setTimeout(120_000);
  const seed = await seedReviewRoutes({ boundMs: 30_000 });
  const uploaded = await page.request.post(`/api/v1/agents/${sessionIds.planner}/artifacts`, {
    headers: { Origin: dashboardOrigin },
    multipart: {
      file: {
        buffer: Buffer.from("%PDF-1.4\n% Typeface proof\n"),
        mimeType: "application/pdf",
        name: "typeface-proof.pdf",
      },
      name: "typeface-proof.pdf",
    },
  });
  expect(uploaded.ok(), await uploaded.text()).toBe(true);
  const { artifact } = (await uploaded.json()) as ArtifactUploadResponse;
  const additional = {
    answers: {
      path: "/answers",
      ready: () => expect(page).toHaveURL(/\/\?show=done$/),
    },
    replies: {
      path: "/replies",
      ready: () => expect(page).toHaveURL(/\/\?type=comment%2Cmessage$/),
    },
    "unsent-edits": {
      path: "/unsent-edits",
      ready: () => expect(page.getByRole("heading", { name: "Unsent edits" })).toBeVisible(),
    },
    "agent-live": {
      path: `/agents/${sessionIds.planner}/live`,
      ready: () => expect(page.getByTestId("agent-conversation")).toBeVisible(),
    },
    "agent-artifact": {
      path: `/agents/${sessionIds.planner}/artifacts/${artifact.slug}`,
      ready: () =>
        expect(page.getByRole("region", { name: "typeface-proof.pdf version 1" })).toBeVisible(),
    },
  };
  expect(ROUTES.length).toBeGreaterThan(0);
  for (const route of ROUTES) {
    const extra = additional[route.id as keyof typeof additional];
    const reviewed = reviewedRoutes.find((row) =>
      (route.paths as readonly string[]).includes(row.pattern)
    );
    const path = extra?.path ?? reviewed?.path(seed);
    if (!path) throw new Error(`No typeface witness for ${route.id}`);
    await test.step(`${route.id} (${path})`, async () => {
      await page.goto(path);
      if (extra) {
        await extra.ready();
      } else if (reviewed) {
        for (const drawn of reviewed.ready(page)) await expect(drawn).toBeVisible();
      }
      const where = `${route.id} (${path})`;
      const stacks = {
        html: await stackOf(page.locator("html")),
        body: await stackOf(page.locator("body")),
        "--font-sans": await rootFontSans(page),
      };
      for (const [element, stack] of Object.entries(stacks))
        expectInter(stack, `${where}: ${element}`);
      await expect.poll(() => typefaceStatuses(page), { message: where }).toEqual(["loaded"]);
      console.log(`c-typeface: ${where}`);
    });
  }
});

test("project document code keeps the monospace face", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const notes = await createProjectDocument("CORE", {
    content: "# Design notes\n\nRead the `code sample`.\n",
    name: "Design notes",
  });
  await page.goto(`/projects/CORE/documents/${notes.artifact.slug}`);
  const code = documentEditor(page).locator("code").filter({ hasText: "code sample" });
  await expect(code).toBeVisible();
  expect(stackFamilies(await stackOf(code))).toEqual([
    "SF Mono",
    "Monaco",
    "Cascadia Code",
    "Consolas",
    "Menlo",
    "monospace",
  ]);
});

// The row carries `@phone` for the first row's reason, and for one of the phone's own: at a phone
// width the link back to the Inbox is the top bar's, which the shell draws below `xl` in place of
// the navigation column the desktop width clicks.
// SLOW(>=2s): the new issue page's own chunk and the typeface's file loaded and read, the build's
// notices fetched, and a navigation back to the Inbox drawn and read again.
test("the new issue page draws the whole document in the shipped typeface @phone", async ({
  context,
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A page in the shipped typeface" });
  await withIssuePage(context, "alice");
  const fontRequests: string[] = [];
  const fontResponses: Promise<Response | null>[] = [];
  page.on("request", (request) => {
    if (!new URL(request.url()).pathname.endsWith(".woff2")) return;
    fontRequests.push(request.url());
    fontResponses.push(request.response());
  });
  await page.goto(`/issues/${issue.key}/conversation`);

  const issuePage = page.locator("[data-issue-page]");
  await expect(issuePage).toBeVisible();
  await expect(issuePage).toContainText(issue.key);
  await expect(issuePage).toContainText(issue.title);

  const families = await fontSetFamilies(page);
  expect(families.filter((family) => sameFamily(family, TYPEFACE))).toHaveLength(1);
  await expect.poll(() => typefaceStatuses(page)).toEqual(["loaded"]);
  expect(families.filter((family) => sameFamily(family, "Inter"))).toEqual([]);

  const address = await typefaceAddress(page);
  expect(fontRequests.length).toBeGreaterThan(0);
  expect([...new Set(fontRequests)]).toEqual([address]);
  for (const answer of fontResponses) {
    const response = await answer;
    expect(response, "the browser's response to the font file").not.toBeNull();
    expect(response?.status()).toBe(200);
    expect(response?.headers()["content-type"]).toBe("font/woff2");
    expect((await response?.body())?.subarray(0, 4).toString("latin1")).toBe("wOF2");
  }

  // `body` is where `createPortal` attaches a menu, outside the page's own element.
  const drawnIn = {
    "--font-sans on html": await rootFontSans(page),
    "[data-issue-page]": await stackOf(issuePage),
    body: await stackOf(page.locator("body")),
    html: await stackOf(page.locator("html")),
  };
  for (const [where, stack] of Object.entries(drawnIn)) {
    expect(stackFamilies(stack)[0]?.toLowerCase(), `${where} draws in \`${stack}\``).toBe(
      TYPEFACE.toLowerCase()
    );
  }

  await expectInterNotices(page);

  // A marker on the window, which a reload would take away with the document.
  await page.evaluate(() => {
    Object.assign(window, { __noReload: 1 });
  });
  // The new page's frame (part D) draws an icon rail in place of today's sidebar and top bar
  // from 768 px up, whose Inbox link goes to the Inbox. Below that it draws no navigation of its
  // own until the header's menu comes, so the row moves through the router's history there: the
  // move a link makes, with no reload.
  const rail = page.getByTestId("icon-rail");
  // The new page was drawn above, and the shell draws the rail in the render that routes to that
  // page, from a width query read as it renders, so one count says whether this width has it.
  if ((await rail.count()) > 0) {
    await rail.getByRole("link", { name: /^Inbox/ }).click();
  } else {
    await page.evaluate(() => {
      window.history.pushState({}, "", "/");
      window.dispatchEvent(new PopStateEvent("popstate"));
    });
  }
  await expect(
    page.locator("main").getByRole("heading", { exact: true, level: 1, name: "Inbox" })
  ).toBeVisible();
  await expect(page.locator("main").getByText("Nothing needs you")).toBeVisible();
  expect(await page.evaluate(() => Reflect.get(window, "__noReload"))).toBe(1);
  expectInter(await stackOf(page.locator("html")), "the Inbox after client navigation");
  await expect(page.locator("[data-issue-page]")).toHaveCount(0);
});

async function expectInterNotices(page: Page): Promise<void> {
  const notices = await page.request.get("/THIRD_PARTY_NOTICES.txt");
  expect(notices.status()).toBe(200);
  const noticesText = await notices.text();
  expect(noticesText).toMatch(/^Inter@4\.1\nLicense: OFL-1\.1$/m);
  expect(noticesText).toContain("SIL OPEN FONT LICENSE Version 1.1");
}

test("Inter and its license appear in the served notices", async ({ page }) => {
  await expectInterNotices(page);
});
