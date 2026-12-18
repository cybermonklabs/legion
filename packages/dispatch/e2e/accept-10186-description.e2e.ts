/** Acceptance probe of cybermonklabs/legion#10186 (INFRA-5939): a priority's page and the open row
 *  of the priorities table move nothing they drew while the description's editor is built and draws
 *  its references' titles, and while the rest of the work loads; the priorities read adds no request
 *  per reference; a priority with no description, and a description citing a deleted record and
 *  records the reader may not read, draw correctly and send or draw no title the reader may not read.
 *
 *  @stack real every row reads what the Go server and Postgres answer: the priorities read's
 *  `description_references` for the signed-in reader, a private project the reader does not see,
 *  and a deleted comment. Each row runs under load: Chromium's CPU slowed four times
 *  (`Emulation.setCPUThrottlingRate`, Lighthouse's mobile rate), beside the busy loops the probe's
 *  pod script runs. */
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

import type {
  BrowserContext,
  BrowserContextOptions,
  CDPSession,
  Page,
  Route,
  TestInfo,
} from "@playwright/test";

import { ISSUE_PAGE_ROWS } from "../web/src/api/issue-pages";
import { POST_MARK_WORDS } from "../web/src/features/refs/post-marks";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  deleteComment,
  patchIssue,
} from "./api";
import { sql } from "./psql";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { expect, test } from "./test";
import { asUser } from "./users";

const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;
const THROTTLE = 4;
const WORK_REGION = '[aria-label="Work advancing this priority"]';
const FIRST_WORK_ROW = `${WORK_REGION} [data-issue-row]`;
const STRIP = `${WORK_REGION} [data-testid="issues-table-status"]`;
const LINKS = `section${WORK_REGION} > p`;
const PAGE_DESCRIPTION = 'section[aria-label="Description"]';
const OTHER_STATUSES = [
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
] as const;

/** Reads of a cited record: the batched reads and each record's own read. */
const CITED_READ =
  /^\/api\/v[12]\/(reference-targets|reference-reads|references)\b|^\/api\/v1\/issues\/[^/]+\/summary$|^\/api\/v1\/(asks|comments|artifacts)\//;

test.setTimeout(600_000);

/** A width other than the project's own, for the 360 px phone run (`ACCEPT_VIEWPORT`). */
const VIEWPORT_WIDTH =
  process.env.ACCEPT_VIEWPORT === undefined ? undefined : Number(process.env.ACCEPT_VIEWPORT);
if (VIEWPORT_WIDTH !== undefined) test.use({ viewport: { height: 780, width: VIEWPORT_WIDTH } });

interface ProbeConfig {
  readonly row: string;
  readonly scope: string;
  readonly strip?: string;
  readonly links?: string;
  readonly secrets?: readonly string[];
}

interface Frame {
  readonly t: number;
  readonly row: number | null;
  readonly stripTop: number | null;
  readonly stripH: number | null;
  readonly linksTop: number | null;
  readonly linksH: number | null;
  readonly descH: number | null;
  readonly scopeBottom: number | null;
  readonly editor: boolean;
  readonly editorTitles: number;
  readonly drawnTitles: number;
  readonly loadingRest: boolean;
}

interface Probe {
  frames: Frame[];
  leaks: string[];
  firstRow: { drawn: Record<string, string>; editor: Record<string, string> } | null;
}

declare global {
  interface Window {
    __accept?: Probe;
  }
}

/** The per-frame probe: in every animation frame, from the document's start, the row's top, the
 *  strip's and the links line's boxes, the description box's height, whether the editor is shown and
 *  how many titles it and the text drawn before it hold; a new entry where any of them changed. A
 *  mutation observer records every private string any change of the DOM ever carried. */
function installProbe(config: ProbeConfig): void {
  const probe: Probe = { firstRow: null, frames: [], leaks: [] };
  window.__accept = probe;
  const rect = (selector: string | undefined) => {
    if (selector === undefined) return null;
    const element = document.querySelector(selector);
    return element === null ? null : element.getBoundingClientRect();
  };
  const titlesOf = (elements: Element[]) => {
    const map: Record<string, string> = {};
    for (const element of elements) {
      const href = element.getAttribute("data-dispatch-href") ?? `#${Object.keys(map).length}`;
      map[href] = `${element.textContent ?? ""} | ${element.getAttribute("aria-label") ?? ""}`;
    }
    return map;
  };
  let last = "";
  const read = () => {
    const row = rect(config.row);
    const scope = document.querySelector(config.scope);
    const description = scope?.querySelector(".dispatch-description") ?? null;
    const editor =
      description === null
        ? null
        : ([...description.querySelectorAll('[role="textbox"]')].find((element) =>
            element.checkVisibility()
          ) ?? null);
    const editorTitles = editor === null ? [] : [...editor.querySelectorAll(".dispatch-reference")];
    const drawnTitles =
      description === null
        ? []
        : [...description.querySelectorAll(".dispatch-reference")].filter(
            (element) =>
              (editor === null || !editor.contains(element)) && element.checkVisibility()
          );
    const strip = rect(config.strip);
    const links = rect(config.links);
    const frame = {
      descH: description === null ? null : description.getBoundingClientRect().height,
      scopeBottom: scope === null ? null : scope.getBoundingClientRect().bottom,
      drawnTitles: drawnTitles.length,
      editor: editor !== null,
      editorTitles: editorTitles.length,
      linksH: links === null ? null : links.height,
      linksTop: links === null ? null : links.top,
      loadingRest:
        config.strip !== undefined &&
        (document.querySelector(config.strip)?.textContent ?? "").includes(
          "Loading the rest of the issues"
        ),
      row: row === null ? null : row.top,
      stripH: strip === null ? null : strip.height,
      stripTop: strip === null ? null : strip.top,
    };
    const key = JSON.stringify(frame);
    if (key !== last) {
      probe.frames.push({ t: performance.now(), ...frame });
      last = key;
    }
    if (row !== null && probe.firstRow === null) {
      probe.firstRow = { drawn: titlesOf(drawnTitles), editor: titlesOf(editorTitles) };
    }
    requestAnimationFrame(read);
  };
  requestAnimationFrame(read);
  const secrets = config.secrets ?? [];
  if (secrets.length > 0) {
    const check = (text: string | null | undefined, where: string) => {
      if (text === null || text === undefined) return;
      for (const secret of secrets) {
        if (text.includes(secret)) probe.leaks.push(`${secret} in ${where}`);
      }
    };
    new MutationObserver((records) => {
      for (const record of records) {
        if (record.type === "childList") {
          for (const node of record.addedNodes) {
            check(node instanceof Element ? node.outerHTML : node.textContent, "an added node");
          }
        } else if (record.type === "characterData") {
          check(record.target.textContent, "a text change");
        } else if (record.attributeName !== null && record.target instanceof Element) {
          check(record.target.getAttribute(record.attributeName), `@${record.attributeName}`);
        }
      }
    }).observe(document, { attributes: true, characterData: true, childList: true, subtree: true });
  }
}

async function underLoad(page: Page): Promise<CDPSession> {
  const cpu = await page.context().newCDPSession(page);
  await cpu.send("Emulation.setCPUThrottlingRate", { rate: THROTTLE });
  return cpu;
}

async function readProbe(page: Page): Promise<Probe> {
  const probe = await page.evaluate(() => window.__accept);
  if (probe === undefined) throw new Error("the probe never ran on the page");
  return probe;
}

/** The frames from the first that draws `from` on. */
function fromFirst(frames: readonly Frame[], from: (frame: Frame) => boolean): Frame[] {
  const at = frames.findIndex(from);
  return at === -1 ? [] : frames.slice(at);
}

/** Each value in turn, a repeat of the one before left out. */
function changes<T>(values: readonly T[]): T[] {
  const out: T[] = [];
  for (const value of values) {
    if (out.length === 0 || JSON.stringify(out.at(-1)) !== JSON.stringify(value)) out.push(value);
  }
  return out;
}

/** The context options of the row's project's device, for a context the row opens itself. */
function deviceOf(testInfo: TestInfo): BrowserContextOptions {
  const use = testInfo.project.use;
  const options: BrowserContextOptions = {};
  if (use.viewport !== undefined) {
    options.viewport =
      VIEWPORT_WIDTH === undefined ? use.viewport : { height: 780, width: VIEWPORT_WIDTH };
  }
  if (use.userAgent !== undefined) options.userAgent = use.userAgent;
  if (use.deviceScaleFactor !== undefined) options.deviceScaleFactor = use.deviceScaleFactor;
  if (use.isMobile !== undefined) options.isMobile = use.isMobile;
  if (use.hasTouch !== undefined) options.hasTouch = use.hasTouch;
  return options;
}

function evidence(testInfo: TestInfo, name: string, data: unknown): void {
  const dir = process.env.ACCEPT_OUT ?? testInfo.outputDir;
  mkdirSync(dir, { recursive: true });
  const file = join(
    dir,
    `${testInfo.project.name}${VIEWPORT_WIDTH === undefined ? "" : `-${VIEWPORT_WIDTH}`}-${name}-r${testInfo.repeatEachIndex}-a${testInfo.retry}.json`
  );
  writeFileSync(file, JSON.stringify(data, null, 1));
}

interface Cited {
  readonly cited: string;
  readonly named: string;
  readonly ops: string;
  readonly ask: string;
  readonly comment: string;
  readonly brief: string;
}

async function seedCited(): Promise<Cited> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const named = await createIssue({ project: "CORE", title: "Curl and TLS" });
  const ops = await createIssue({ project: "OPS", title: "Rotate the signing keys" });
  const ask = await createAsk(cited.key, { question: "Which item builds the method?" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  const brief = await createIssueArtifact(cited.key, {
    content: "# The brief\n",
    name: "The order of the priorities, with the quotes of each ruling made on it since the first brief.md",
  });
  return {
    ask: ask.id,
    brief: brief.artifact.slug,
    cited: cited.key,
    comment: comment.id,
    named: named.key,
    ops: ops.key,
  };
}

/** Production's shape: about 1,500 characters of prose and a list, citing six references - an ask,
 *  a comment, an issue by its bare key, a document, and two issues by their addresses - or, with
 *  `cites` false, the same prose with each reference written as plain words. */
function productionDescription(c: Cited, cites = true): string {
  const ref = (address: string, words: string) => (cites ? address : words);
  return [
    `Maintainers enroll open-source projects, and the team answers them: sign-ups and inbound requests, the external pull requests, publishing chosen work to the public repository, and the licence and provenance records of what it publishes. This priority is not the method that makes the work; the method is the item "Build a method for the work" (${ref(`dispatch://${c.cited}/ask/${c.ask}`, "the item that builds the method, as asked")}). Placed directly below customer sales, which were deleted on 2026-11-21, so it now follows ${ref(c.named, "the curl item")} (${ref(`dispatch://${c.cited}/comment/${c.comment}`, "the note that moved the order")}).`,
    "",
    `From the brief approved on 2026-11-19, corrected to the rulings of 2026-11-21: ${ref(`dispatch://${c.cited}/artifact/${c.brief}@v1`, "the brief of the order, first version")}. The order of 2026-11-17, with its quotes, is ${ref(`dispatch://${c.cited}`, "the order item")}. The keys are rotated under ${ref(`dispatch://${c.ops}`, "the key rotation")} before anything is published, and every published repository carries the licence file the brief names.`,
    "",
    "Done when: every enrolled project has an owner on the team; every inbound request is answered within two working days; each publication names its source commit and its licence; and the provenance record of each published file can be read back from the public repository without access to the private one.",
    "",
    "- Sign-ups and inbound requests",
    "- External pull requests",
    "- Publishing chosen work",
    "- Licence and provenance records",
  ].join("\n");
}
const PRODUCTION_TITLES = 6;

async function addWork(priority: string, count: number, statuses = false): Promise<void> {
  const keys: string[] = [];
  const projects = ["CORE", "OPS"];
  for (let at = 0; at < count; at += 8) {
    const batch = await Promise.all(
      Array.from({ length: Math.min(8, count - at) }, (_, offset) =>
        createIssue({
          advances: [priority],
          force: true,
          project: projects[(at + offset) % projects.length] ?? "CORE",
          title: `Work item ${at + offset + 1}`,
        })
      )
    );
    keys.push(...batch.map((issue) => issue.key));
  }
  if (statuses) {
    for (const [at, status] of OTHER_STATUSES.entries()) {
      await patchIssue(keys[at] ?? "", { status });
    }
  }
}

/** What one page load of a priority's page shows, read until the page is quiet. */
async function loadPriorityPage(
  page: Page,
  priority: string,
  titles: number,
  options: { hold?: boolean; secrets?: readonly string[]; text: string }
) {
  await page.addInitScript(installProbe, {
    links: LINKS,
    row: FIRST_WORK_ROW,
    scope: PAGE_DESCRIPTION,
    secrets: options.secrets,
    strip: STRIP,
  } satisfies ProbeConfig);
  const library = Promise.withResolvers<void>();
  const wholeRead = Promise.withResolvers<void>();
  const held: string[] = [];
  if (options.hold === true) {
    await page.route(EDITOR_LIBRARY, async (route: Route) => {
      held.push("library");
      await library.promise;
      await route.fallback();
    });
    await page.route(
      (url) =>
        url.pathname === "/api/v1/issues" &&
        url.searchParams.has("advances") &&
        !url.searchParams.has("limit"),
      async (route: Route) => {
        held.push("whole");
        await wholeRead.promise;
        await route.fallback();
      }
    );
  }
  const listings: string[] = [];
  page.on("response", async (response) => {
    const url = new URL(response.url());
    if (url.pathname === "/api/v1/priorities" && !url.searchParams.has("summary")) {
      listings.push(await response.text().catch(() => ""));
    }
  });
  const traffic = watchApiRequests(page);
  const cpu = await underLoad(page);
  try {
    await page.goto(`/priorities/${priority}`);
    const main = page.getByTestId("main-content");
    const firstRow = main.locator(FIRST_WORK_ROW).first();
    await expect(firstRow).toBeVisible({ timeout: 120_000 });
    if (options.hold === true) {
      wholeRead.resolve();
      await expect(main.getByRole("group", { name: "Issues by status" })).toBeVisible({
        timeout: 60_000,
      });
      library.resolve();
    }
    const editor = main.getByRole("textbox", { exact: true, name: "Description" });
    await expect(editor).toBeVisible({ timeout: 120_000 });
    await expect(editor).toContainText(options.text, { timeout: 60_000 });
    await expect.soft(editor.locator(".dispatch-reference"), "the editor's titles").toHaveCount(titles, { timeout: 60_000 });
    await expect(main.getByRole("group", { name: "Issues by status" })).toBeVisible({
      timeout: 60_000,
    });
    await expectLoadSettled(traffic);
  } finally {
    library.resolve();
    wholeRead.resolve();
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 }).catch(() => undefined);
    await cpu.detach().catch(() => undefined);
  }
  const probe = await readProbe(page);
  const editorTitles = await page
    .locator(`${PAGE_DESCRIPTION} [role="textbox"] .dispatch-reference`)
    .evaluateAll((elements) =>
      elements.map((element) => ({
        href: element.getAttribute("data-dispatch-href"),
        label: element.getAttribute("aria-label"),
        text: element.textContent,
      }))
    );
  return { editorTitles, held, listings, probe, traffic };
}

function pageFacts(probe: Probe) {
  const frames = fromFirst(probe.frames, (frame) => frame.row !== null);
  return {
    firstFrame: frames[0],
    frames: frames.length,
    linksBoxes: changes(frames.map((frame) => [frame.linksTop, frame.linksH])),
    loadingRestSeen: frames.some((frame) => frame.loadingRest),
    rowTops: changes(frames.map((frame) => frame.row)),
    stripBoxes: changes(frames.map((frame) => [frame.stripTop, frame.stripH])),
    stripHeights: changes(frames.map((frame) => frame.stripH)),
    titlesAtFirstRow:
      frames[0] === undefined ? undefined : frames[0].drawnTitles + frames[0].editorTitles,
  };
}

async function citedSeed(work: number, statuses: boolean) {
  const cited = await seedCited();
  const priority = await createPriority({
    description: productionDescription(cited),
    owner: "alice",
    title: "Description drawn before its editor",
  });
  await addWork(priority.id, work, statuses);
  return { cited, priority: priority.id };
}

// (1) and (2), the order the load falls in: nothing held, under load, a work of one row more than
// the work's first page in eight statuses over two projects.
test("accept (1)(2) natural: the priority page's first row, status strip and Open in line hold their place under load @phone", async ({
  page,
}, testInfo) => {
  const scene = await citedSeed(ISSUE_PAGE_ROWS + 1, true);
  const load = await loadPriorityPage(page, scene.priority, PRODUCTION_TITLES, {
    text: "Licence and provenance records",
  });
  const facts = pageFacts(load.probe);
  const citedReads = load.traffic.requests.filter((request) => CITED_READ.test(request.path));
  evidence(testInfo, "natural", {
    citedReads,
    editorTitles: load.editorTitles,
    facts,
    frames: load.probe.frames,
    requests: load.traffic.byRoute(),
    total: load.traffic.total(),
  });
  expect.soft(
    facts.rowTops,
    "(1) the first row's top in each frame from its first until the page is quiet"
  ).toHaveLength(1);
  expect.soft(
    facts.titlesAtFirstRow,
    "(1) the references' titles the description drew in the first frame of the first row"
  ).toBe(PRODUCTION_TITLES);
  expect.soft(
    facts.stripHeights,
    "(2) the status strip's height in each frame from the first row's first until the page is quiet"
  ).toHaveLength(1);
  expect.soft(facts.stripHeights[0], "(2) the strip stands in the first row's first frame").not.toBe(
    null
  );
  expect.soft(
    facts.linksBoxes,
    "(2) the Open in line's top and height in each frame from the first row's first until the page is quiet"
  ).toHaveLength(1);
  expect.soft(citedReads, "(3) the page's reads of the records the description cites").toEqual([]);
});

// (1) and (2) in the worst order: the editor's library and the work's whole read held until the
// first row is on the page, under load.
test("accept (1)(2) held: the priority page's first row, status strip and Open in line hold their place when the library and the whole read land after the first row @phone", async ({
  page,
}, testInfo) => {
  const scene = await citedSeed(ISSUE_PAGE_ROWS + 1, true);
  const load = await loadPriorityPage(page, scene.priority, PRODUCTION_TITLES, {
    hold: true,
    text: "Licence and provenance records",
  });
  const facts = pageFacts(load.probe);
  const citedReads = load.traffic.requests.filter((request) => CITED_READ.test(request.path));
  evidence(testInfo, "held", {
    citedReads,
    editorTitles: load.editorTitles,
    facts,
    frames: load.probe.frames,
    held: load.held,
    requests: load.traffic.byRoute(),
    total: load.traffic.total(),
  });
  expect([...load.held].sort(), "the row held the library and the whole read").toEqual([
    "library",
    "whole",
  ]);
  expect.soft(facts.loadingRestSeen, "the waiting strip was drawn while the whole read was held").toBe(
    true
  );
  expect.soft(
    facts.rowTops,
    "(1) the first row's top in each frame from its first until the page is quiet"
  ).toHaveLength(1);
  expect.soft(
    facts.titlesAtFirstRow,
    "(1) the references' titles the description drew in the first frame of the first row"
  ).toBe(PRODUCTION_TITLES);
  expect.soft(
    facts.stripHeights,
    "(2) the status strip's height in each frame from the first row's first until the page is quiet"
  ).toHaveLength(1);
  expect.soft(facts.stripHeights[0], "(2) the strip stands in the first row's first frame").not.toBe(
    null
  );
  expect.soft(
    facts.linksBoxes,
    "(2) the Open in line's top and height in each frame from the first row's first until the page is quiet"
  ).toHaveLength(1);
  expect.soft(citedReads, "(3) the page's reads of the records the description cites").toEqual([]);
});

/** Opens priority `open`'s row of the priorities table under load and reads, from the first frame
 *  that draws its description, the next row's top until the page is quiet. */
async function openTableRow(
  page: Page,
  open: { id: string; order: string; title: string },
  next: string,
  titles: number,
  options: { hold: boolean; text?: string; secrets?: readonly string[] }
) {
  const rowOf = (id: string) => `tr:has(a[data-priority-link][href$="/priorities/${id}"])`;
  await page.addInitScript(installProbe, {
    row: rowOf(next),
    scope: rowOf(open.id),
    secrets: options.secrets,
  } satisfies ProbeConfig);
  const library = Promise.withResolvers<void>();
  const held: string[] = [];
  if (options.hold) {
    await page.route(EDITOR_LIBRARY, async (route: Route) => {
      held.push("library");
      await library.promise;
      await route.fallback();
    });
  }
  await page.goto("/priorities");
  const priorities = page.getByRole("region", { name: "Priorities" });
  const disclosure = priorities.getByRole("button", { name: `Open ${open.order} ${open.title}` });
  await expect(disclosure).toBeVisible({ timeout: 120_000 });
  const before = watchApiRequests(page);
  await expectLoadSettled(before);
  const traffic = watchApiRequests(page);
  const cpu = await underLoad(page);
  try {
    await disclosure.click();
    const box = page.locator(`${rowOf(open.id)} .dispatch-description`);
    await expect(box).toBeVisible({ timeout: 60_000 });
    library.resolve();
    const editor = page.getByRole("textbox", {
      exact: true,
      name: `Description of ${open.order}`,
    });
    await expect(editor).toBeVisible({ timeout: 120_000 });
    if (options.text !== undefined) {
      await expect(editor).toContainText(options.text, { timeout: 60_000 });
    }
    await expect(editor.locator(".dispatch-reference")).toHaveCount(titles, { timeout: 60_000 });
    await expectLoadSettled(traffic);
  } finally {
    library.resolve();
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 }).catch(() => undefined);
    await cpu.detach().catch(() => undefined);
  }
  const probe = await readProbe(page);
  // From the first frame that draws the open description with the next row laid out under the
  // open row: the open's own growth is laid out first (the table measures the row it grew).
  const frames = fromFirst(
    probe.frames,
    (frame) =>
      frame.descH !== null &&
      frame.row !== null &&
      frame.scopeBottom !== null &&
      Math.abs(frame.row - frame.scopeBottom) <= 2
  );
  const fromDescription = fromFirst(probe.frames, (frame) => frame.descH !== null);
  return {
    citedReads: traffic.requests.filter((request) => CITED_READ.test(request.path)),
    descHeights: changes(frames.map((frame) => frame.descH)),
    firstFrame: frames[0],
    held,
    nextRowTops: changes(frames.map((frame) => frame.row)),
    nextRowTopsFromFirstDescriptionFrame: changes(fromDescription.map((frame) => frame.row)),
    probe,
    requests: traffic.byRoute(),
    titlesAtFirstFrame:
      frames[0] === undefined ? undefined : frames[0].drawnTitles + frames[0].editorTitles,
  };
}

for (const hold of [false, true]) {
  test(`accept (1) table ${hold ? "held" : "natural"}: the priorities table's open row moves nothing under it while its editor is built and draws its references @phone`, async ({
    page,
  }, testInfo) => {
    const cited = await seedCited();
    const first = await createPriority({
      description: productionDescription(cited),
      owner: "alice",
      title: "Description drawn before its editor",
    });
    const second = await createPriority({
      description: "The priority under the open one.",
      owner: "alice",
      title: "The next priority",
    });
    await addWork(first.id, 3);
    const opened = await openTableRow(
      page,
      { id: first.id, order: "#1", title: "Description drawn before its editor" },
      second.id,
      PRODUCTION_TITLES,
      { hold, text: "Licence and provenance records" }
    );
    evidence(testInfo, `table-${hold ? "held" : "natural"}`, opened);
    if (hold) expect(opened.held, "the row held the editor's library").toEqual(["library"]);
    expect(
      opened.nextRowTops,
      "(1) the next row's top in each frame from the first that draws the open description until the page is quiet"
    ).toHaveLength(1);
    expect(
      opened.titlesAtFirstFrame,
      "(1) the references' titles drawn in the first frame of the open description"
    ).toBe(PRODUCTION_TITLES);
    expect(opened.citedReads, "(3) the open row's reads of the records it cites").toEqual([]);
  });
}

// (3) The priorities read adds no request per reference: the same page, its description citing six
// references or none, makes the same requests.
test("accept (3): a description citing six references costs the page no request more than one citing none @phone", async ({
  browser,
}, testInfo) => {
  const cited = await seedCited();
  const citing = await createPriority({
    description: productionDescription(cited, true),
    owner: "alice",
    id: "p6-cites",
    title: "Cites six",
  });
  const plain = await createPriority({
    description: productionDescription(cited, false),
    owner: "alice",
    id: "p0-cites",
    title: "Cites none",
  });
  await addWork(citing.id, 3);
  await addWork(plain.id, 3);
  const loads: Record<string, unknown> = {};
  const counts: Record<string, { total: number; byRoute: unknown; cited: unknown }> = {};
  for (const [name, id, titles] of [
    ["six", citing.id, PRODUCTION_TITLES],
    ["none", plain.id, 0],
  ] as const) {
    const context = await asUser(browser, "alice", deviceOf(testInfo));
    try {
      const page = await context.newPage();
      const load = await loadPriorityPage(page, id, titles, {
        text: "Licence and provenance records",
      });
      counts[name] = {
        byRoute: load.traffic.byRoute(),
        cited: load.traffic.requests.filter((request) => CITED_READ.test(request.path)),
        total: load.traffic.total(),
      };
      loads[name] = { facts: pageFacts(load.probe), requests: load.traffic.requests };
    } finally {
      await context.close();
    }
  }
  evidence(testInfo, "requests", { counts, loads });
  expect(counts.six?.cited, "(3) reads of the cited records, six references").toEqual([]);
  expect(counts.six?.total, "(3) the page's requests, six references against none").toBe(
    counts.none?.total
  );
  expect(counts.six?.byRoute, "(3) the page's requests by route, six references against none").toEqual(
    counts.none?.byRoute
  );
});

// (4a) A priority with no description: its page and its open row move nothing.
test("accept (4a): a priority with no description moves nothing on its page or in its open row @phone", async ({
  page,
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" });
  const empty = await createPriority({ description: "", owner: "alice", title: "Nothing written" });
  const next = await createPriority({
    description: "The priority under the empty one.",
    owner: "alice",
    title: "The next priority",
  });
  await addWork(empty.id, 3);
  const load = await loadPriorityPage(page, empty.id, 0, { hold: true, text: "" });
  const facts = pageFacts(load.probe);
  const listing = JSON.parse(load.listings.at(-1) ?? "{}") as {
    priorities?: { id: string; description_references?: unknown }[];
  };
  const row = listing.priorities?.find((one) => one.id === empty.id);
  const context = await asUser(browser, "alice", deviceOf(testInfo));
  let opened: Awaited<ReturnType<typeof openTableRow>>;
  try {
    opened = await openTableRow(
      await context.newPage(),
      { id: empty.id, order: "#1", title: "Nothing written" },
      next.id,
      0,
      { hold: true }
    );
  } finally {
    await context.close();
  }
  evidence(testInfo, "empty", { facts, frames: load.probe.frames, opened, row });
  expect(row, "the listing's row of the priority").toBeDefined();
  expect(row?.description_references, "(4a) the references of no description").toBeUndefined();
  expect(facts.rowTops, "(4a) the first row's top until the page is quiet").toHaveLength(1);
  expect(
    opened.nextRowTops,
    "(4a) the next row's top from the first frame of the open empty description until the page is quiet"
  ).toHaveLength(1);
});

// (4b) A description citing a deleted comment, a key no issue holds, tokens shaped like keys, and
// four records of a private project the reader does not see: no title of a record the reader may
// not read is sent or drawn, and the first row stays; the project's owner gets them.
test("accept (4b): deleted and unreadable references send and draw no title the reader may not read @phone", async ({
  page,
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "PRIV", name: "Private" });
  await createProject({ key: "OPS", name: "Ops" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const gone = await createComment(cited.key, { body: "This note is deleted." });
  await deleteComment(gone.id);
  const secret = await createIssue({ project: "PRIV", title: "Quokka migration ledger" });
  const secretAsk = await createAsk(secret.key, { question: "Which quokka moves first?" });
  const secretComment = await createComment(secret.key, { body: "Quokka note." });
  const secretDoc = await createIssueArtifact(secret.key, {
    content: "# Quokka\n",
    name: "Quokka brief of the vault.md",
  });
  const description = [
    `The public order is dispatch://${cited.key}; the note that moved it (dispatch://${cited.key}/comment/${gone.id}) was deleted, and CORE-999 was never filed. Hashes are SHA-256 and text is UTF-8 throughout.`,
    "",
    `The vault work is dispatch://${secret.key}, asked as dispatch://${secret.key}/ask/${secretAsk.id}, noted at dispatch://${secret.key}/comment/${secretComment.id}, and briefed in dispatch://${secret.key}/artifact/${secretDoc.artifact.slug}@v1.`,
  ].join("\n");
  const priority = await createPriority({ description, owner: "alice", title: "Cites the vault" });
  await addWork(priority.id, 3);
  // PRIV is alice's and private, so bob does not see it (as github-line-snippets.e2e.ts's VAULT).
  await sql("update projects set visibility = 'private' where key = 'PRIV'");
  expect(await sql("select visibility from projects where key = 'PRIV'"), "PRIV made private").toBe(
    "private"
  );
  const secrets = ["Quokka migration ledger", "Quokka brief of the vault"];
  const privRefs = [
    `dispatch://${secret.key}`,
    `dispatch://${secret.key}/ask/${secretAsk.id}`,
    `dispatch://${secret.key}/comment/${secretComment.id}`,
    `dispatch://${secret.key}/artifact/${secretDoc.artifact.slug}@v1`,
  ];

  const readAs = async (context: BrowserContext, readerPage: Page, titles: number) => {
    const load = await loadPriorityPage(readerPage, priority.id, titles, {
      hold: true,
      secrets,
      text: "briefed in",
    });
    const v2 = await context.request.get("/api/v2/priorities?limit=50", {
      headers: { "Dispatch-Trees": "1" },
    });
    const v2Text = await v2.text();
    const v1Text = load.listings.at(-1) ?? "";
    const v1 = JSON.parse(v1Text || "{}") as {
      priorities?: { id: string; description_references?: Record<string, unknown>[] }[];
    };
    const members =
      v1.priorities?.find((one) => one.id === priority.id)?.description_references ?? [];
    return { load, members, v1Text, v2Status: v2.status(), v2Text };
  };

  // alice owns PRIV and reads it; bob does not see it.
  const owner = await readAs(page.context(), page, 6);
  const bobContext = await asUser(browser, "bob", deviceOf(testInfo));
  let outsider: Awaited<ReturnType<typeof readAs>>;
  try {
    outsider = await readAs(bobContext, await bobContext.newPage(), 2);
  } finally {
    await bobContext.close();
  }
  const record = (reader: typeof owner) => ({
    editorTitles: reader.load.editorTitles,
    facts: pageFacts(reader.load.probe),
    firstRow: reader.load.probe.firstRow,
    leaks: reader.load.probe.leaks,
    members: reader.members,
    v1HasSecret: secrets.filter((one) => reader.v1Text.includes(one)),
    v2HasSecret: secrets.filter((one) => reader.v2Text.includes(one)),
    v2Status: reader.v2Status,
  });
  evidence(testInfo, "unreadable", { alice: record(owner), bob: record(outsider), privRefs });

  // The instrument sees a title where the reader may read it: alice, who owns PRIV.
  expect(
    secrets.filter((one) => owner.v1Text.includes(one)),
    "control: the private titles in alice's priorities read"
  ).toEqual(secrets);
  expect(owner.load.probe.leaks.length, "control: the private titles drawn on alice's page").toBeGreaterThan(0);

  const outsiderMembers = outsider.members.filter((member) => privRefs.includes(String(member.ref)));
  expect.soft(
    secrets.filter((one) => outsider.v1Text.includes(one)),
    "(4) the private titles in bob's v1 priorities read"
  ).toEqual([]);
  expect.soft(
    secrets.filter((one) => outsider.v2Text.includes(one)),
    "(4) the private titles in bob's v2 priorities read"
  ).toEqual([]);
  expect.soft(
    outsiderMembers.map((member) => ({ fields: Object.keys(member).sort(), gone: member.gone, name: member.name })),
    "(4) bob's members of the private references: gone, named nothing, and carrying nothing else"
  ).toEqual(privRefs.map(() => ({ fields: ["gone", "kind", "name", "ref"], gone: true, name: "" })));
  expect.soft(outsider.load.probe.leaks, "(4) the private titles ever drawn on bob's page").toEqual([]);
  for (const ref of privRefs) {
    expect.soft(
      outsider.load.editorTitles.filter((title) => title.href === ref),
      `(4) bob's editor title of ${ref}`
    ).toEqual([]);
  }
  const deletedTitle = outsider.load.editorTitles.find(
    (title) => title.href === `dispatch://${cited.key}/comment/${gone.id}`
  );
  expect.soft(deletedTitle?.text ?? "", "(4) the deleted comment's title").toContain(
    POST_MARK_WORDS.deleted_by
  );
  expect.soft(
    pageFacts(outsider.load.probe).rowTops,
    "(4) bob's first row's top until the page is quiet"
  ).toHaveLength(1);
});

// (4c) A cited comment deleted, and a cited issue renamed, while the page is open: the editor draws
// the comment as deleted and names the issue by its new title, with no reload, as it does for every
// other text whose references it reads itself.
test("accept (4c): a cited comment deleted and a cited issue renamed while the page is open are redrawn with no reload @phone", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  const priority = await createPriority({
    description: `The order is dispatch://${cited.key}, moved by the note dispatch://${cited.key}/comment/${comment.id} on 2026-11-21.`,
    owner: "alice",
    title: "Cites a comment",
  });
  await addWork(priority.id, 3);
  await page.goto(`/priorities/${priority.id}`);
  const editor = page
    .getByTestId("main-content")
    .getByRole("textbox", { exact: true, name: "Description" });
  const commentTitle = editor.locator(
    `.dispatch-reference[data-dispatch-href="dispatch://${cited.key}/comment/${comment.id}"]`
  );
  const issueTitle = editor.locator(`.dispatch-reference[data-dispatch-href="dispatch://${cited.key}"]`);
  await expect(commentTitle).toContainText("comment by");
  await expect(commentTitle).not.toContainText(POST_MARK_WORDS.deleted_by);
  await expect(issueTitle).toHaveAttribute("aria-label", /The order of the priorities/);
  const before = { comment: await commentTitle.textContent(), issue: await issueTitle.getAttribute("aria-label") };
  await deleteComment(comment.id);
  await patchIssue(cited.key, { title: "The order, renamed" });
  await expect
    .soft(commentTitle, "(4c) the deleted comment's title, with no reload")
    .toContainText(POST_MARK_WORDS.deleted_by);
  await expect
    .soft(issueTitle, "(4c) the renamed issue's title, with no reload")
    .toHaveAttribute("aria-label", /The order, renamed/);
  evidence(testInfo, "live", {
    after: { comment: await commentTitle.textContent(), issue: await issueTitle.getAttribute("aria-label") },
    before,
  });
});

// (3) and (1) on the priorities table's first load: the closed rows' excerpts read no record their
// descriptions cite, the read of the priorities answering their titles, and the row under one stays
// where it was first drawn.
test("accept (3) table load: the priorities table's closed rows read no cited record and move nothing @phone", async ({
  page,
}, testInfo) => {
  const cited = await seedCited();
  const first = await createPriority({
    description: productionDescription(cited),
    owner: "alice",
    title: "Cites six",
  });
  const second = await createPriority({
    description: "The priority under the one that cites six.",
    owner: "alice",
    title: "The next priority",
  });
  await addWork(first.id, 3);
  const rowOf = (id: string) => `tr:has(a[data-priority-link][href$="/priorities/${id}"])`;
  await page.addInitScript(installProbe, {
    row: rowOf(second.id),
    scope: rowOf(first.id),
  } satisfies ProbeConfig);
  const traffic = watchApiRequests(page);
  const cpu = await underLoad(page);
  try {
    await page.goto("/priorities");
    await expect(
      page.getByRole("region", { name: "Priorities" }).getByRole("button", { name: "Open #1 Cites six" })
    ).toBeVisible({ timeout: 120_000 });
    await expectLoadSettled(traffic);
  } finally {
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 }).catch(() => undefined);
    await cpu.detach().catch(() => undefined);
  }
  const probe = await readProbe(page);
  const frames = fromFirst(probe.frames, (frame) => frame.row !== null);
  const citedReads = traffic.requests.filter((request) => CITED_READ.test(request.path));
  const nextRowTops = changes(frames.map((frame) => frame.row));
  evidence(testInfo, "table-load", { citedReads, frames, nextRowTops, requests: traffic.byRoute() });
  expect.soft(citedReads, "(3) the priorities page's reads of the records its descriptions cite").toEqual([]);
  expect
    .soft(nextRowTops, "(1) the second row's top in each frame from its first until the page is quiet")
    .toHaveLength(1);
});
