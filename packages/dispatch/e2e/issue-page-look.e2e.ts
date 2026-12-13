/** Every route takes the shipped `Dispatch Inter` face from the shared :root stack.
 *  The route table drives one browser row per route, with real seeded content before its stacks
 *  are read. The licence row also checks the browser's font response, the build's notices and a
 *  client-side move back to the Inbox without losing the typeface.
 *
 *  @stack real its rows read Dispatch's API, font response and /THIRD_PARTY_NOTICES.txt. */

import { ROUTES, type RouteId } from "../web/src/route-data";
import { listedSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createPriority,
  createProject,
  createProjectDocument,
  publishAgentStreamFrame,
  uploadAgentPicture,
} from "./api";
import {
  PIPELINE_AT,
  seedDeliveryFixture,
  seedPipelineFixture,
  TIMELINE_FIXTURE_QUERY,
} from "./delivery-seed";
import { documentEditor } from "./editor";
import { setBrokerDeviceGrant } from "./fake-broker-helpers";
import { withIssuePage } from "./issue-page-option";
import { TYPEFACE, typefaceAddress, typefaceStatuses } from "./issue-page-typeface";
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

/** Root and portal text take Inter, while code keeps its monospace face. */
async function expectAppTypeface(page: Page): Promise<void> {
  for (const [where, stack] of Object.entries({
    "--font-sans on html": await rootFontSans(page),
    body: await stackOf(page.locator("body")),
    html: await stackOf(page.locator("html")),
  })) {
    expect(stackFamilies(stack)[0]?.toLowerCase(), `${where} draws in \`${stack}\``).toBe(
      TYPEFACE.toLowerCase()
    );
  }
  await expect.poll(() => typefaceStatuses(page)).toEqual(["loaded"]);
  const codeStacks = await page.locator("code, pre").evaluateAll((elements) =>
    elements.map((element) => ({
      element: element.localName,
      stack: getComputedStyle(element).fontFamily,
    }))
  );
  for (const { element, stack } of codeStacks) {
    const families = stackFamilies(stack);
    expect(
      families.some((family) => /mono/i.test(family)),
      `${element} draws in \`${stack}\``
    ).toBe(true);
    expect(families.some((family) => sameFamily(family, TYPEFACE))).toBe(false);
  }
}

async function seedTypefaceIssue() {
  await createProject({ key: "CORE", name: "Core" });
  return createIssue({ project: "CORE", title: "A page in the shipped typeface" });
}

async function seedTypefaceSession() {
  const session = listedSession("019a8370-0000-7000-8000-000000000001", "Typeface");
  await setLiveSessions([session]);
  return { ...session, machineId: session.machine_id ?? "typeface-host" };
}

async function seedTypefaceBroadcast() {
  const session = await seedTypefaceSession();
  return createBroadcast({
    body: "Read the shipped typeface.",
    delivery: "aside",
    session_ids: [session.session_id],
  });
}

interface TypefaceVisit {
  readonly path: string;
  readonly drawn: readonly Locator[];
}

/** Every router id needs its own concrete path and proof that its real page drew. */
const TYPEFACE_ROUTES: Readonly<
  Record<RouteId, (page: Page) => TypefaceVisit | Promise<TypefaceVisit>>
> = {
  inbox: async (page) => {
    const issue = await seedTypefaceIssue();
    const question = "Which typeface should this page use?";
    await createAsk(issue.key, { options: [{ label: "Keep Inter" }], question }, { as: "agent" });
    return {
      drawn: [page.locator("main").getByText(question, { exact: true }).first()],
      path: "/",
    };
  },
  answers: async (page) => {
    const issue = await seedTypefaceIssue();
    const question = "Which typeface should this page use?";
    const ask = await createAsk(
      issue.key,
      { options: [{ label: "Keep Inter" }], question },
      { as: "agent" }
    );
    await answerAsk(ask.id, { expected_edited_at: null, selected: ["Keep Inter"] });
    return {
      drawn: [
        page.getByRole("heading", { name: "Answered by you" }),
        page.getByRole("region", { exact: true, name: "Answered by you" }).getByText(question),
      ],
      path: "/answers",
    };
  },
  replies: (page) => ({
    drawn: [
      page.locator("main").getByRole("heading", { level: 1, name: "Inbox" }),
      page.locator("main").getByText("Nothing needs you"),
    ],
    path: "/replies",
  }),
  agents: async (page) => {
    const session = await seedTypefaceSession();
    return {
      drawn: [page.locator(`[data-agent-row="${session.session_id}"]`)],
      path: "/agents",
    };
  },
  broadcasts: async (page) => {
    const broadcast = await seedTypefaceBroadcast();
    return {
      drawn: [page.getByRole("region", { name: "Broadcasts" }).getByText(broadcast.body)],
      path: "/agents/broadcasts",
    };
  },
  broadcast: async (page) => {
    const broadcast = await seedTypefaceBroadcast();
    return {
      drawn: [
        page.getByRole("region", { exact: true, name: "Broadcast" }).getByText(broadcast.body),
      ],
      path: `/agents/broadcasts/${broadcast.id}`,
    };
  },
  "agent-live": async (page) => {
    const session = await seedTypefaceSession();
    await publishAgentStreamFrame(
      session.session_id,
      {
        frames: [
          {
            kind: "message",
            message: {
              at: 1_000,
              id: "typeface-reply",
              parts: [{ text: "The shipped typeface is ready.", type: "text" }],
              role: "assistant",
              streaming: false,
            },
            seq: 1,
            v: 1,
          },
        ],
        session_id: session.session_id,
        v: 1,
      },
      "replay"
    );
    return {
      drawn: [
        page.getByTestId("agent-message-assistant").getByText("The shipped typeface is ready."),
      ],
      path: `/agents/${session.session_id}/live`,
    };
  },
  "agent-artifact": async (page) => {
    const session = await seedTypefaceSession();
    const slug = await uploadAgentPicture(session.session_id, "Typeface sample.png");
    return {
      drawn: [page.getByTestId("artifact-header").getByText("Typeface sample.png")],
      path: `/agents/${session.session_id}/artifacts/${slug}`,
    };
  },
  machines: async (page) => {
    const session = await seedTypefaceSession();
    return {
      drawn: [page.getByTestId("machines-page").locator(`[data-machine="${session.machineId}"]`)],
      path: "/machines",
    };
  },
  machine: async (page) => {
    const session = await seedTypefaceSession();
    return {
      drawn: [
        page
          .getByTestId("machine-page")
          .getByRole("heading", { level: 1, name: session.machineId }),
        page.getByTestId("machine-none-in-tmux"),
      ],
      path: `/machines/${encodeURIComponent(session.machineId)}`,
    };
  },
  issue: async (page) => {
    const issue = await seedTypefaceIssue();
    return {
      drawn: [page.locator("[data-issue-page]").getByText(issue.title, { exact: true })],
      path: `/issues/${issue.key}/conversation`,
    };
  },
  priorities: async (page) => {
    const priority = await createPriority({ owner: "alice", title: "Use the shipped typeface" });
    return {
      drawn: [page.getByRole("table", { name: "Priorities table" }).getByText(priority.title)],
      path: "/priorities",
    };
  },
  priority: async (page) => {
    const priority = await createPriority({ owner: "alice", title: "Use the shipped typeface" });
    return {
      drawn: [
        page
          .getByTestId("priority-header")
          .getByRole("heading", { level: 1 })
          .filter({ hasText: priority.title }),
      ],
      path: `/priorities/${priority.id}`,
    };
  },
  project: async (page) => {
    const issue = await seedTypefaceIssue();
    return {
      drawn: [page.locator("#project-issues-panel tr[data-issue-row]").getByText(issue.title)],
      path: "/projects/CORE",
    };
  },
  "project-document": async (page) => {
    await createProject({ key: "CORE", name: "Core" });
    const notes = await createProjectDocument("CORE", {
      content: "# Typeface notes\n\nA paragraph with `monospace code` in the shipped typeface.\n",
      name: "Typeface notes",
    });
    return {
      drawn: [documentEditor(page).getByText("A paragraph with", { exact: false })],
      path: `/projects/CORE/documents/${notes.artifact.slug}`,
    };
  },
  "machine-login": async (page) => {
    await setBrokerDeviceGrant(true);
    return {
      drawn: [page.getByLabel("Code shown on the machine")],
      path: "/credentials/machine",
    };
  },
  settings: (page) => ({
    drawn: [
      page.getByRole("heading", { level: 1, name: "Settings" }),
      page.getByRole("checkbox", { name: "Set P0 (new token)" }),
    ],
    path: "/settings",
  }),
  delivery: async (page) => {
    await seedDeliveryFixture();
    return {
      drawn: [page.getByTestId("delivery-chart").locator("canvas").first()],
      path: `/delivery?${TIMELINE_FIXTURE_QUERY}`,
    };
  },
  pipeline: async (page) => {
    await seedPipelineFixture();
    return {
      drawn: [page.getByRole("heading", { name: "PR CI: slowest jobs" })],
      path: `/pipeline?at=${encodeURIComponent(PIPELINE_AT)}`,
    };
  },
  person: async (page) => {
    const issue = await seedTypefaceIssue();
    await createComment(
      issue.key,
      { body: "This person reads the shipped typeface." },
      { login: "bob" }
    );
    return {
      drawn: [
        page
          .getByRole("list", { name: "Person nodes" })
          .getByText("This person reads the shipped typeface."),
      ],
      path: "/people/bob",
    };
  },
  "not-found": (page) => ({
    drawn: [page.getByRole("heading", { name: "Page not found" })],
    path: "/no-such-typeface-page",
  }),
};

for (const route of ROUTES) {
  // SLOW(>=2s): the route's real seeded content and any lazy chunk load before its font stacks are read.
  test(`${route.id} takes the app's own Inter first`, async ({ context, page }) => {
    if (route.id === "issue") await withIssuePage(context, "alice");
    const visit = await TYPEFACE_ROUTES[route.id](page);
    await page.goto(visit.path);
    for (const drawn of visit.drawn) await expect(drawn).toBeVisible();
    if (route.id === "replies" && route.redirectTo !== undefined) {
      await expect(page).toHaveURL(
        new RegExp(`${route.redirectTo.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`)
      );
    }
    if (route.id !== "not-found") {
      await expect(page.getByRole("heading", { name: "Page not found" })).toHaveCount(0);
    }
    await expectAppTypeface(page);
  });
}

// Kept under this exact title for the app typeface licence check.
// @phone: the shell's phone navigation also keeps the shared root stack after a route change.
// SLOW(>=2s): reads the font response and notices, then moves back to the Inbox without reloading.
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

  const notices = await page.request.get("/THIRD_PARTY_NOTICES.txt");
  expect(notices.status()).toBe(200);
  const noticesText = await notices.text();
  expect(noticesText).toMatch(/^Inter@4\.1\nLicense: OFL-1\.1$/m);
  expect(noticesText).toContain("SIL OPEN FONT LICENSE Version 1.1");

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
  await expectAppTypeface(page);
  await expect(page.locator("[data-issue-page]")).toHaveCount(0);
});
