/** @stack stub
 *  Which of the shell's lazy chunks a page's first load fetches: the margin's code only on a route
 *  where the margin draws, and the Markdown engine's only on a route whose first screen draws
 *  Markdown, where its load starts before the issue read. Each reads what the browser fetches
 *  over one fixed answer, so each runs against a
 *  recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). */
import { expect, type Page, type Request } from "@playwright/test";

import {
  createAsk,
  createIssue,
  createProject,
  putArchitectureSource,
  syncArchitectureSource,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { stubbed } from "./stub/stub-test";

const session = {
  actor: { id: "e2e-shell-chunks", kind: "session" as const },
  as: "agent" as const,
};

/** An issue whose spec opens with a heading, and an ask on it, which puts it in the Inbox. */
const test = stubbed(async () => {
  await createProject({ key: "SHELL", name: "Shell chunks" });
  const issue = await createIssue({
    project: "SHELL",
    spec: "# The first heading\n\nThe spec's first paragraph.",
    title: "Shell chunks issue",
  });
  await createAsk(issue.key, { question: "Does the margin draw here?" }, session);
  return { issueKey: issue.key };
});

/** The chunks of the margin's code and of the Markdown engine, by the name each file starts
 *  with. */
const MARGIN_OR_ENGINE =
  /\/assets\/(Margin|ThreadCard|lib-headless|block-ids|markdown-serializer|proof-schema)-/;
/** The Markdown engine's largest file, 272,469 of its 397,000 bytes at `main` `e3ffe20c`: a page
 *  that fetched it has fetched the engine, not only the small module that imports it. */
const ENGINE = /\/assets\/block-ids-/;
/** Every file of the engine that `markdown-engine.ts`'s two imports load. */
const ENGINE_FILES =
  /\/assets\/(lib-headless|block-ids|empty-list-paragraph|syntax|hard-break-before-html|task-check-outside-item|proof-schema|markdown-serializer)-/;

/** Each request the page sends from now on, in the order the browser sends them. */
function requestsOf(page: Page): Request[] {
  const sent: Request[] = [];
  page.on("request", (request) => sent.push(request));
  return sent;
}

/** Waits until 1,500 ms pass with no request of the page in flight, or 15 s. */
async function settled(page: Page): Promise<void> {
  let inFlight = 0;
  let last = Date.now();
  const moved = () => {
    last = Date.now();
  };
  page.on("request", () => {
    inFlight++;
    moved();
  });
  const ended = () => {
    inFlight--;
    moved();
  };
  page.on("requestfinished", ended);
  page.on("requestfailed", ended);
  const start = Date.now();
  while (Date.now() - start < 15_000 && (inFlight > 0 || Date.now() - last < 1_500)) {
    await page.waitForTimeout(100);
  }
}

// The row takes its `scene` for what the fixture does with it: the sign-in and the recording
// (`stub/stub-test.ts`). A row that takes none loads the page signed out and replays nothing.
test("a route with no margin and no Markdown fetches neither the margin's chunks nor the Markdown engine's @pr", async ({
  page,
  scene: _recording,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const sent = requestsOf(page);
  const settling = settled(page);
  await page.goto("/settings");
  // The page and the shell around it drew, so the margin had its chance to mount: an absence read
  // off a page that never drew would pass for any build.
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
  await settling;
  expect(
    sent
      .map((request) => new URL(request.url()).pathname)
      .filter((path) => MARGIN_OR_ENGINE.test(path))
  ).toEqual([]);
});

test("the margin draws on an issue opened after the Inbox @pr", async ({ page, scene }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await page.locator(`a[href^="/issues/${scene.issueKey}"]`).first().click();
  await page.getByRole("tab", { name: "Spec" }).click();
  await expect(page.getByTestId("desktop-margin-shell")).toBeVisible();
});

// The engine is fetched before the app's first render on a page that draws Markdown (`main.tsx`),
// not when the first body draws: a page that waited for its body would fetch it only after its own
// read had answered. The stub answers each read at once from its recording, so the order checked
// is of the requests' starts; the row waits for the two requests, and then for the page to settle,
// since the spec's body comes through the document room, which the stub does not replay. Each file
// of the engine is fetched once and answers 200: a second import under another URL would fetch it
// again.
test("on a Markdown route the engine's chunk is requested before the issue read @pr", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const sent = requestsOf(page);
  const issuePath = `/api/v1/issues/${scene.issueKey}`;
  const both = Promise.all([
    page.waitForRequest((request) => ENGINE.test(new URL(request.url()).pathname)),
    page.waitForRequest(
      (request) => request.method() === "GET" && new URL(request.url()).pathname === issuePath
    ),
  ]);
  const settling = settled(page);
  await page.goto(`/issues/${scene.issueKey}/spec`);
  await both;
  const started = sent.map((request) => `${request.method()} ${new URL(request.url()).pathname}`);
  const engine = started.findIndex((line) => ENGINE.test(line));
  const issueRead = started.indexOf(`GET ${issuePath}`);
  expect(engine, `${started[engine]} before ${started[issueRead]}`).toBeLessThan(issueRead);
  await settling;
  const engineRequests = sent.filter((request) =>
    ENGINE_FILES.test(new URL(request.url()).pathname)
  );
  const names = engineRequests.map((request) =>
    new URL(request.url()).pathname.replace(/-[\w-]{8}\.js$/, "")
  );
  expect(names, names.join(", ")).toEqual([...new Set(names)]);
  for (const request of engineRequests) {
    expect((await request.response())?.status(), request.url()).toBe(200);
  }
});

/** One architecture component, whose body the Architecture view draws as Markdown. The sync is
 *  the seeding's own check that the component reached the project, and runs in record mode alone. */
const architectureTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  await seedFakeGithub({
    "legion/arch": {
      contents: "read",
      files: { "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n" },
      installation_id: 101,
    },
  });
  await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
  expect((await syncArchitectureSource("CORE", "legion/arch")).last_error).toBeNull();
  return { project: "CORE" };
});

// The Architecture view of a component draws the component's body as Markdown on its first screen,
// so the project's own chunk starts the engine's load with the page's first reads
// (`ProjectPage.tsx`), before the architecture read starts, rather than once the body mounts after
// that read answers.
architectureTest(
  "on the Architecture view of a component the engine is requested before the architecture read @pr",
  async ({ page, scene }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const architecturePath = `/api/v1/projects/${scene.project}/architecture`;
    const sent = requestsOf(page);
    const both = Promise.all([
      page.waitForRequest((request) => ENGINE.test(new URL(request.url()).pathname)),
      page.waitForRequest(
        (request) =>
          request.method() === "GET" && new URL(request.url()).pathname === architecturePath
      ),
    ]);
    await page.goto(`/projects/${scene.project}/architecture?component=platform`);
    await both;
    const started = sent.map((request) => `${request.method()} ${new URL(request.url()).pathname}`);
    const engine = started.findIndex((line) => ENGINE.test(line));
    const read = started.indexOf(`GET ${architecturePath}`);
    expect(engine, `${started[engine]} before ${started[read]}`).toBeLessThan(read);
  }
);
