/** `PREVIEW_URL=<preview> bun threads-look.ts [issue key]`, from this file's directory: the
 *  browser look of check c-production of Threads' reviewed design (dispatch://INFRA-6935,
 *  Verification v15; plan v35, Implementing 8 and "After the merge").
 *
 *  It is one of a pair. This file is the thin runner: it drives a preview in Chromium, presses
 *  what the look presses and reads the page into plain data (`LookState`). `threads-look-judge.ts`
 *  holds every assertion: it judges what this file read and gives the lines the run prints
 *  (`judge`). `threads-look.test.ts` runs the judge against stand-in states with no browser:
 *  envoy-go-checks runs it from the repository root in its own step, "Test the Threads preview
 *  judge against stand-ins (no browser)" (`.github/workflows/ci-job-envoy-go-checks.yaml`). No
 *  lane runs this runner, and it is no Playwright row
 *  (dispatch://INFRA-6935/comment/bcf36ec9-94ee-40df-b33a-28e87ea92854,
 *  dispatch://INFRA-6935/comment/0299758b-85d7-4751-9d67-d64b3c093f43).
 *
 *  It looks at a preview of the merge commit, which the preview recipe serves with the check's
 *  issue copied from production, and never at production, whose page signs a person in by a
 *  session cookie alone: `GET /auth/whoami` reads the cookie identity and nothing else, and no
 *  credential an agent holds gives one
 *  (dispatch://INFRA-6935/comment/bb1472ad-90ff-4059-b4dc-320330cdaa2a). In one headless Chromium
 *  it opens `/issues/<key>/threads?issue_page=new` at 1440 × 900 and at 390 × 844 (`WINDOWS`),
 *  each width in a browser context of its own signed in by the preview's development sign-in
 *  (`/auth/_dev/signin`, its one credential: it sends no bearer token). At each width the judge
 *  asserts that the page answers 200 and signs in; that Threads' root is the column's width within
 *  1 px and the list takes the whole column; that the bar above the list is `main`'s `ControlRow`,
 *  holding in its order the search box, the switch "Thread list", Filter, View and New thread as
 *  its main action at 1440, and at 390 its phone form with the choice that is on, and its count,
 *  in the name's place; that the first row carries its kind word, its first line and its last
 *  activity; that a press on it opens the record across the whole column with "Back to the list",
 *  and that "Back to the list" brings the list back with that row `aria-current="page"`; that no
 *  request fails, a read the page cancels itself (`net::ERR_ABORTED`) aside; and that the page does
 *  not scroll sideways. "No request fails" leaves out the reads of the GitHub proxy
 *  (`/api/github/`), and prints each with its answer on a `LEFT OUT of "no request fails":` line: a
 *  preview's fake GitHub holds nothing of the repository, so a failure there says nothing about the
 *  merge (dispatch://INFRA-6935/comment/8ed7cd67-c2ea-4415-9501-3a529bfe29c2). At 1440 the runner
 *  also presses New thread, and the judge asserts that the issue's own agents (the route's holder,
 *  the claim's holder and the issue's agents) stand first in the chooser; that each option keeps
 *  its place over 30 s while the shell reads the registry again, read at the open and after each
 *  answer of `GET /api/v1/agents` in the 30 s, the first read's rows in the first read's places
 *  each time and no answer in the 30 s a failure; and that one Tab from the chooser's filter, and
 *  a choice, each put the focus in the message box. It types nothing in the box.
 *
 *  It sends no request of its own: every request is the page's. Who the issue's own agents are, it
 *  takes from the page's own answers of the issue, of its collaborators and of the registry
 *  (`watchOwnReads`). It writes nothing, whatever the page does: every context routes every
 *  request, lets a GET or a HEAD through, and answers any other method itself with a 204 and an
 *  empty body, sending it nowhere, and prints an `ANSWERED:` line for each. So the read mark the
 *  page sends once a record of a thread the reader wrote in has stood open for one second
 *  (`PUT /api/v1/me/threads/{id}/read`, content REC-14) never reaches the preview; the runner holds
 *  the record open for `RECORD_MS` so that such a mark meets the fence. The live socket,
 *  `/ws/live`, whose upgrade is a GET and whose frames subscribe to reads, goes through; any other
 *  websocket is kept in the browser, connected to nothing, with a `KEPT:` line. The look's last
 *  assertion is that no request other than a GET or a HEAD left the browser.
 *
 *  A run prints a first line naming the browser and the preview, then the `ANSWERED:` and `KEPT:`
 *  lines as the fence meets them, then the judge's lines: one `PASS: <assertion>: <what it read>`
 *  line per assertion that holds, the width first where the assertion is one width's, and a last
 *  line, `all 25 assertions passed` with exit 0, or the first failure,
 *  `FAIL: <assertion>: <what it read>`, with exit 1. Where the page does not give a fact (an
 *  element not drawn within 30 s, a press that times out), the runner reads no further, and the
 *  assertion that reads that fact fails with what it met. An input it refuses exits 2; a browser
 *  it cannot start or reach prints `FAIL: the driver stopped: <why>` and exits 1. Its inputs:
 *  - `PREVIEW_URL`, the preview's address as the browser reaches it. It refuses the address
 *    `DISPATCH_URL` names, which is production's.
 *  - `PREVIEW_LOGIN`, optional, the login the development sign-in signs in, `threads-look` where
 *    unset. A preview takes any login.
 *  - `PREVIEW_CDP`, optional, the CDP address of a running Chromium the runner drives
 *    (`chromium.connectOverCDP`), such as the preview Job's own browser, which the preview recipe
 *    says a run drives rather than a browser in the pod. Unset, it launches Playwright's headless
 *    Chromium where it runs.
 *  - The issue key, optional, its one argument: `INFRA-1196` (`SUBJECT`), the check's own subject,
 *    where it is given none.
 *
 *  From this file's directory, driving a preview Job's own Chromium, which reaches the preview on
 *  its own loopback:
 *
 *      PREVIEW_URL=http://127.0.0.1:8766 PREVIEW_CDP=http://<the Job pod's address>:9229 \
 *        bun threads-look.ts
 *
 *  The check's negative control is the same run against a preview of the merge commit's first
 *  parent, which must fail. */
import {
  type Browser,
  type BrowserContext,
  chromium,
  type Locator,
  type Page,
  type Request,
  type Response,
} from "@playwright/test";

import {
  type Box,
  type ChooserOption,
  CONTROL,
  type CollaboratorsRead,
  type FirstRowRead,
  type FocusRead,
  type IssueRead,
  judge,
  LOOK_MS,
  type LookWindow,
  type PageAnswer,
  type PartRead,
  type PhoneBarRead,
  type RegistryAgent,
  type RegistryAnswerRead,
  type RequestAnswer,
  type Sideways,
  WAIT_MS,
  WIDE_BAR,
  WINDOWS,
  type WideBarRead,
  type WidthFacts,
  type WidthLook,
  type Widths,
  WORDS,
  where,
} from "./threads-look-judge";

/** The issue the look opens: check c-production's own subject, the issue its run names
 *  (dispatch://INFRA-6935/artifact/verification-md check c-production), copied into the preview
 *  from production by the preview recipe. */
const SUBJECT = "INFRA-1196";

/** How long after a registry answer the options are read again: the page's render of it. */
const SETTLE_MS = 500;

/** How long the opened record stays open: past the one second after which the page marks a
 *  thread the reader wrote in read (`PUT /api/v1/me/threads/{id}/read`, content REC-14), so such
 *  a mark meets the write fence. */
const RECORD_MS = 1_500;

/** The login the development sign-in signs in where `PREVIEW_LOGIN` names none: any login
 *  works on a preview, and this one says what signed in (the preview recipe). */
const DEFAULT_LOGIN = "threads-look";

// =============================================================================================
// The inputs
// =============================================================================================

const [issueKey = SUBJECT, ...extra] = Bun.argv.slice(2);
const previewUrl = (process.env.PREVIEW_URL ?? "").trim();
const login = (process.env.PREVIEW_LOGIN ?? "").trim() || DEFAULT_LOGIN;
const cdp = (process.env.PREVIEW_CDP ?? "").trim();

/** Refuses the run's inputs with one line and exit 2. */
function refuse(why: string): never {
  console.error(`threads-look.ts: ${why}`);
  console.error(
    "usage: PREVIEW_URL=<preview> [PREVIEW_LOGIN=<login>] [PREVIEW_CDP=<cdp address>] bun threads-look.ts [issue key]"
  );
  process.exit(2);
}

if (extra.length > 0)
  refuse(`one argument at most, the issue key; it was given ${extra.length + 1}`);
if (!/^[A-Z][A-Z0-9]*-\d+$/.test(issueKey)) refuse(`${issueKey} is no issue key`);
if (previewUrl === "") refuse("PREVIEW_URL is unset: name the preview of the merge commit");
const base = URL.canParse(previewUrl) ? new URL(previewUrl) : refuse(`PREVIEW_URL is no address`);
if (base.protocol !== "http:" && base.protocol !== "https:") {
  refuse(`PREVIEW_URL is no http or https address`);
}
const production = (process.env.DISPATCH_URL ?? "").trim();
if (URL.canParse(production) && new URL(production).origin === base.origin) {
  refuse("PREVIEW_URL names DISPATCH_URL, production: the look runs against a preview alone");
}
if (cdp !== "" && !URL.canParse(cdp)) refuse("PREVIEW_CDP is no address");

/** The first line of what an error says. */
function reason(error: unknown): string {
  const text = error instanceof Error ? error.message : String(error);
  return text.split("\n")[0] ?? text;
}

/** `WidthFacts` as the runner fills it in, one fact at a time. */
type Writable<T> = { -readonly [K in keyof T]: T[K] };

// =============================================================================================
// The credential, the write fence and the page's own answers
// =============================================================================================

/** The run's one credential: the preview's development sign-in, a GET that answers a redirect to
 *  `path` with the session cookie, which the browser then sends to the preview alone. No other
 *  credential goes anywhere, and no bearer token at all (decision
 *  dispatch://INFRA-6935/comment/bb1472ad-90ff-4059-b4dc-320330cdaa2a). Answers the page's own
 *  answer, after the redirect, and the sign-in's status. */
async function signIn(page: Page, path: string): Promise<PageAnswer> {
  const address = new URL("/auth/_dev/signin", base);
  address.searchParams.set("login", login);
  address.searchParams.set("next", path);
  const answer = await page.goto(address.href, { timeout: WAIT_MS, waitUntil: "domcontentloaded" });
  if (answer === null) throw new Error(`GET ${where(address.href, base.origin)} drew no document`);
  let first = answer.request();
  for (let before = first.redirectedFrom(); before !== null; before = before.redirectedFrom()) {
    first = before;
  }
  const signedIn = first === answer.request() ? null : await first.response();
  return { path, signIn: signedIn?.status() ?? null, status: answer.status(), url: answer.url() };
}

/** Every request one width's browser context sent, as the write fence met it, with the answers
 *  read until the look stopped reading the page (`frozen`), so that a request the context's close
 *  cuts off is no failure; and its websockets. */
interface RequestLog {
  readonly answeredHere: Set<Request>;
  readonly answers: Map<Request, RequestAnswer[]>;
  frozen: boolean;
  readonly sent: Request[];
  readonly sockets: { readonly kept: string[]; readonly out: string[] };
}

/** Puts the write fence on `context`, before its first page, and logs what it meets in `log`. */
async function fence(context: BrowserContext, log: RequestLog): Promise<void> {
  const note = (request: Request, answer: RequestAnswer) => {
    if (log.frozen) return;
    const answers = log.answers.get(request) ?? [];
    answers.push(answer);
    log.answers.set(request, answers);
  };
  context.on("request", (request) => log.sent.push(request));
  context.on("response", (response) => {
    note(response.request(), { status: response.status() });
  });
  context.on("requestfailed", (request) => {
    note(request, { failed: request.failure()?.errorText ?? "" });
  });
  await context.route(
    () => true,
    async (route) => {
      const request = route.request();
      const method = request.method();
      try {
        if (method === "GET" || method === "HEAD") {
          await route.continue();
          return;
        }
        log.answeredHere.add(request);
        console.log(
          `ANSWERED: ${method} ${where(request.url(), base.origin)} with a 204 here; it reached no server`
        );
        await route.fulfill({ body: "", status: 204 });
      } catch {
        // The page or its context closed while the request waited: nothing went out.
      }
    }
  );
  await context.routeWebSocket(
    () => true,
    (socket) => {
      const url = new URL(socket.url());
      if (url.host === base.host && url.pathname === "/ws/live") {
        log.sockets.out.push(url.pathname);
        socket.connectToServer();
        return;
      }
      log.sockets.kept.push(url.pathname);
      console.log(
        `KEPT: the websocket ${where(socket.url(), base.origin)} in the browser; it reached no server`
      );
    }
  );
}

/** The body of the page's own last answer of each read that names the issue's own agents, unset
 *  until the page reads it: the runner takes them from the page rather than read Dispatch itself.
 *  A body that cannot be read is null. */
interface OwnReads {
  collaborators?: Promise<CollaboratorsRead | null>;
  issue?: Promise<IssueRead | null>;
  registry?: Promise<readonly RegistryAgent[] | null>;
}

/** Keeps, in arrival order, the page's answers of the issue, its collaborators and the registry
 *  over the life of `context`. */
function watchOwnReads(context: BrowserContext): OwnReads {
  const reads: OwnReads = {};
  const issue = `/api/v1/issues/${issueKey}`;
  context.on("response", (response) => {
    const url = new URL(response.url());
    if (url.host !== base.host || response.request().method() !== "GET") return;
    if (response.status() >= 400) return;
    if (url.pathname === issue) reads.issue = response.json().catch(() => null);
    if (url.pathname === `${issue}/collaborators`) {
      reads.collaborators = response.json().catch(() => null);
    }
    if (url.pathname === "/api/v1/agents") reads.registry = response.json().catch(() => null);
  });
  return reads;
}

// =============================================================================================
// Reading the page
// =============================================================================================

/** Whether `locator` is drawn within `WAIT_MS`: a wait, named apart from the suite's `drawn`
 *  helpers, each of which reads the page at one instant (`e2e/zero-wait-probes.ts` reads a call
 *  by its name). */
async function drawnWithin(locator: Locator): Promise<boolean> {
  try {
    await locator.first().waitFor({ state: "visible", timeout: WAIT_MS });
    return true;
  } catch {
    return false;
  }
}

/** Reads no further unless `locator` is drawn within `WAIT_MS`. */
async function shown(locator: Locator, what: string): Promise<void> {
  if (!(await drawnWithin(locator)))
    throw new Error(`${what} is not drawn within ${WAIT_MS / 1000} s`);
}

/** `read`'s answer once two reads a quarter second apart agree. */
async function settled<T>(what: string, read: () => Promise<T>): Promise<T> {
  const until = Date.now() + WAIT_MS;
  let last = await read();
  for (;;) {
    await Bun.sleep(250);
    const now = await read();
    if (JSON.stringify(now) === JSON.stringify(last)) return now;
    if (Date.now() > until) throw new Error(`${what} did not hold still for ${WAIT_MS / 1000} s`);
    last = now;
  }
}

/** `read`'s answer once `holds` takes it, or the last answer where `WAIT_MS` passes first. */
async function until<T>(read: () => Promise<T>, holds: (value: T) => boolean): Promise<T> {
  const end = Date.now() + WAIT_MS;
  let value = await read();
  while (!holds(value) && Date.now() < end) {
    await Bun.sleep(250);
    value = await read();
  }
  return value;
}

/** The box of the one element `locator` finds, where it finds one and draws it; else null. */
async function drawnBox(locator: Locator): Promise<Box | null> {
  // Each caller reads a part the page has shown: the wide bar, drawn before the first row that
  // `shown` waited for, or the phone bar's parts once `drawnWithin` waited for that bar. A count
  // other than one answers null, which the judge fails.
  return (await locator.count()) === 1 ? await locator.boundingBox({ timeout: WAIT_MS }) : null;
}

function readWidths(page: Page): Promise<Widths> {
  return settled("the widths", () =>
    page.evaluate((name): Widths => {
      const column = document.querySelector<HTMLElement>('[data-testid="issue-column"]');
      const root = document.querySelector<HTMLElement>(
        `[data-issue-page] section[aria-label="${name}"]`
      );
      const widthOf = (selector: string): number | null => {
        const element = root?.querySelector<HTMLElement>(selector) ?? null;
        if (element === null || element.getClientRects().length === 0) return null;
        return Math.round(element.getBoundingClientRect().width * 10) / 10;
      };
      const style = column === null ? null : getComputedStyle(column);
      const inner =
        column === null || style === null
          ? 0
          : column.clientWidth -
            Number.parseFloat(style.paddingLeft) -
            Number.parseFloat(style.paddingRight);
      return {
        column: Math.round(inner * 10) / 10,
        list: widthOf("[data-thread-list]"),
        record: widthOf("[data-thread-main]"),
        root: Math.round((root?.getBoundingClientRect().width ?? 0) * 10) / 10,
      };
    }, WORDS.threads)
  );
}

async function readSideways(page: Page, state: string): Promise<Sideways> {
  const read = await page.evaluate(() => ({
    clientWidth: document.documentElement.clientWidth,
    innerWidth: window.innerWidth,
    scrollWidth: document.documentElement.scrollWidth,
  }));
  return { ...read, state };
}

/** The element that holds the focus, as a line names it. */
function focusOf(page: Page): Promise<string> {
  return page.evaluate(() => {
    const element = document.activeElement;
    if (element === null || element === document.body) return "nothing";
    const name = element.getAttribute("aria-label") ?? element.getAttribute("placeholder") ?? "";
    return `${element.tagName.toLowerCase()}${name === "" ? "" : ` "${name}"`}`;
  });
}

/** Whether `locator` holds the focus. */
function focused(locator: Locator): Promise<boolean> {
  return locator.evaluate((element) => element === document.activeElement);
}

/** The words of an element, with each run of white space one space. */
async function wordsOf(locator: Locator): Promise<string> {
  return ((await locator.textContent()) ?? "").replace(/\s+/g, " ").trim();
}

/** The words of the first element `locator` finds, "" where it finds none. */
async function wordsOfFirst(locator: Locator): Promise<string> {
  // Read inside the list's first row once `shown` waited for it, which draws its kind, first
  // line and activity with it; a part it does not draw reads "", which the judge fails.
  return (await locator.count()) > 0 ? wordsOf(locator.first()) : "";
}

function readOptions(list: Locator): Promise<ChooserOption[]> {
  return list.getByRole("option").evaluateAll((options) =>
    options.map((option) => {
      const at = option.id.lastIndexOf("-option-");
      return {
        name: option.getAttribute("aria-label") ?? (option.textContent ?? "").trim(),
        target: at < 0 ? "" : decodeURIComponent(option.id.slice(at + "-option-".length)),
      };
    })
  );
}

/** Where the focus went once `box` holds it, or `WAIT_MS` passed first. */
async function focusAfter(page: Page, box: Locator): Promise<FocusRead> {
  const inBox = await until(() => focused(box), Boolean);
  const focus = await focusOf(page);
  const boxCharacters = (await box.inputValue()).length;
  return { boxCharacters, focus, inBox };
}

// =============================================================================================
// The look at one width
// =============================================================================================

/** The look at one width, in a browser context of its own. It never throws: where it cannot read
 *  a fact, `stopped` says why, and the facts it read before stand. */
async function lookAt(browser: Browser, size: LookWindow): Promise<WidthLook> {
  const log: RequestLog = {
    answeredHere: new Set(),
    answers: new Map(),
    frozen: false,
    sent: [],
    sockets: { kept: [], out: [] },
  };
  const facts: Writable<WidthFacts> = {};
  let stopped: string | undefined;
  let context: BrowserContext | undefined;
  try {
    context = await browser.newContext({
      serviceWorkers: "block",
      viewport: { height: size.height, width: size.width },
    });
    await fence(context, log);
    const own = watchOwnReads(context);
    await capture(await context.newPage(), size, facts, own);
  } catch (error) {
    stopped = reason(error);
  } finally {
    log.frozen = true;
    await context?.close().catch(() => undefined);
  }
  return {
    ...facts,
    requests: log.sent.map((request) => ({
      answers: log.answers.get(request) ?? [],
      answeredHere: log.answeredHere.has(request),
      method: request.method(),
      url: request.url(),
    })),
    sockets: log.sockets,
    stopped,
    width: size.width,
  };
}

/** Reads each fact of `WidthFacts` into `facts`, in the look's order, pressing what the look
 *  presses. Where the page does not give a fact, it throws what it met. */
async function capture(
  page: Page,
  size: LookWindow,
  facts: Writable<WidthFacts>,
  own: OwnReads
): Promise<void> {
  const path = `/issues/${issueKey}/threads?issue_page=new`;
  const whoami = page
    .waitForResponse(
      (response) => {
        const url = new URL(response.url());
        return url.host === base.host && url.pathname === "/auth/whoami";
      },
      { timeout: WAIT_MS }
    )
    .then(
      (response) => response,
      () => null
    );
  facts.answer = await signIn(page, path);
  const signedIn = await whoami;
  facts.whoami =
    signedIn === null
      ? null
      : { body: await signedIn.json().catch(() => null), status: signedIn.status() };

  const threads = page
    .locator("[data-issue-page]")
    .getByRole("region", { exact: true, name: WORDS.threads });
  const list = threads.locator("[data-thread-list]");
  const rows = list.locator("[data-thread-row]");
  const sideways: Sideways[] = [];
  await shown(threads, "the Threads view");
  await shown(rows, "the list's first row");
  facts.list = await readWidths(page);
  sideways.push(await readSideways(page, "the list"));

  const bar = list.locator(`[data-control="${CONTROL.controlRow}"]`);
  const phoneBar = bar.locator("[data-threads-phone-bar]");
  if (size.bar === "wide") facts.wideBar = await readWideBar(page, bar, phoneBar, rows);
  else facts.phoneBar = await readPhoneBar(page, bar, phoneBar);

  const firstRow = rows.first();
  const first = await readFirstRow(rows);
  facts.firstRow = first;
  const id = first.order[0] ?? "";
  const backToList = threads.getByRole("button", { exact: true, name: WORDS.backToList });
  await firstRow.getByRole("link").click({ timeout: WAIT_MS });
  await shown(threads.locator(`[data-thread-main] [data-thread-record="${id}"]`), "its record");
  await shown(backToList, `"${WORDS.backToList}"`);
  facts.record = await readWidths(page);
  await Bun.sleep(RECORD_MS);
  sideways.push(await readSideways(page, "the record"));

  await backToList.click({ timeout: WAIT_MS });
  const row = list.locator(`[data-thread-row="${id}"]`);
  await shown(row, `row ${id}`);
  const link = row.getByRole("link");
  facts.back = {
    current: await until(
      () => link.getAttribute("aria-current"),
      (value) => value === "page"
    ),
  };
  sideways.push(await readSideways(page, "the list again"));

  if (size.chooser) {
    await readChooser(page, threads, bar, facts, own);
    sideways.push(await readSideways(page, "New thread"));
  }
  facts.sideways = sideways;
}

/** The bar at 1440: how many of each part of `WIDE_BAR` it holds and where, its actions, New
 *  thread's fill, and its box above the first row's. */
async function readWideBar(
  page: Page,
  bar: Locator,
  phoneBar: Locator,
  rows: Locator
): Promise<WideBarRead> {
  const control = (name: string) => bar.locator(`[data-control="${name}"]`);
  const parts: PartRead[] = [];
  for (const { control: name, label, part, role } of WIDE_BAR) {
    const found = control(name).and(
      page.getByRole(
        role,
        typeof label === "string" ? { exact: true, name: label } : { name: label }
      )
    );
    parts.push({ count: await found.count(), part, x: (await drawnBox(found))?.x ?? null });
  }
  const newThread = control(CONTROL.barAction).and(
    page.getByRole("button", { exact: true, name: WORDS.newThread })
  );
  // New thread draws with the bar, before the first row that `shown` waited for; where the bar
  // holds no one New thread its fill is null, which the judge fails.
  const newThreads = await newThread.count();
  const fill =
    newThreads === 1
      ? await newThread.evaluate((element) => getComputedStyle(element).backgroundColor)
      : null;
  return {
    actions: await control(CONTROL.barAction).count(),
    bar: await drawnBox(bar),
    controlRows: await bar.count(),
    fill,
    firstRow: await drawnBox(rows.first()),
    parts,
    phoneForms: await phoneBar.count(),
  };
}

/** The bar at 390: its phone form, the name place's words, and the choice the switch in "Thread
 *  options" marks pressed, read by a press on that button and an Escape. */
async function readPhoneBar(page: Page, bar: Locator, phoneBar: Locator): Promise<PhoneBarRead> {
  const choice = phoneBar.locator("[data-threads-phone-choice]");
  const options = phoneBar.getByRole("button", { exact: true, name: WORDS.threadOptions });
  const newThread = phoneBar
    .locator(`[data-control="${CONTROL.barAction}"]`)
    .and(page.getByRole("button", { exact: true, name: WORDS.newThread }));
  const phoneForm = await drawnWithin(phoneBar);
  const namePlace = phoneForm && (await drawnWithin(choice));
  const read = {
    controlRows: await bar.count(),
    named: namePlace ? await wordsOf(choice) : "",
    namePlace,
    namePlaceBox: await drawnBox(choice),
    newThread: await newThread.count(),
    options: await options.count(),
    optionsBox: await drawnBox(options),
    phoneForm,
  };
  if (read.options !== 1) return { ...read, panel: null };
  await options.click({ timeout: WAIT_MS });
  const panel = page.getByRole("dialog", { exact: true, name: WORDS.threadOptions });
  if (!(await drawnWithin(panel))) {
    return { ...read, panel: { drawn: false, pressed: [], shutByEscape: false } };
  }
  const pressed = await panel
    .getByRole("group", { exact: true, name: WORDS.threadList })
    .locator('button[aria-pressed="true"]')
    .evaluateAll((buttons) =>
      buttons.map((button) => (button.textContent ?? "").replace(/\s+/g, " ").trim())
    );
  await page.keyboard.press("Escape");
  const open = await until(
    () => panel.count(),
    (count) => count === 0
  );
  return { ...read, panel: { drawn: true, pressed, shutByEscape: open === 0 } };
}

/** The list's rows in order, and its first row's kind, first line and last activity. */
async function readFirstRow(rows: Locator): Promise<FirstRowRead> {
  const row = rows.first();
  const time = row.locator("[data-thread-activity] time");
  // Read inside the list's first row once `shown` waited for it, which draws its activity with
  // it; a row with no time reads "", which the judge fails.
  const times = await time.count();
  const datetime = times > 0 ? ((await time.first().getAttribute("datetime")) ?? "") : "";
  return {
    age: await wordsOfFirst(time),
    datetime,
    firstLine: await wordsOfFirst(row.locator("[data-thread-first-line]")),
    order: await rows.evaluateAll((elements) =>
      elements.map((element) => element.getAttribute("data-thread-row") ?? "")
    ),
    kind: await wordsOfFirst(row.locator("[data-thread-kind]")),
  };
}

/** New thread's chooser at 1440: its options at the open with the page's own answers that name
 *  the issue's agents; its options after each answer of the registry in the `LOOK_MS` after; one
 *  Tab from its filter; and a choice. */
async function readChooser(
  page: Page,
  threads: Locator,
  bar: Locator,
  facts: Writable<WidthFacts>,
  own: OwnReads
): Promise<void> {
  const panel = threads.locator("[data-new-thread]");
  const chooser = page.getByRole("listbox", { exact: true, name: WORDS.chooserList });
  const box = panel
    .locator('[data-thread-box="new"]')
    .getByRole("textbox", { exact: true, name: WORDS.messageBox });

  await bar
    .locator(`[data-control="${CONTROL.barAction}"]`)
    .and(page.getByRole("button", { exact: true, name: WORDS.newThread }))
    .click({ timeout: WAIT_MS });
  await shown(panel, "New thread");
  await shown(chooser.getByRole("option"), "the chooser's first option");
  const answered = await until(
    async () => own,
    (reads) =>
      reads.issue !== undefined && reads.collaborators !== undefined && reads.registry !== undefined
  );
  const [collaborators, issue, registry] = await Promise.all([
    answered.collaborators,
    answered.issue,
    answered.registry,
  ]);
  const options = await settled("the chooser's options", () => readOptions(chooser));
  facts.chooser = {
    collaborators: collaborators ?? null,
    issue: issue ?? null,
    options,
    registry: registry ?? null,
  };

  const answers: { readonly at: number; readonly response: Response }[] = [];
  const opened = Date.now();
  const onResponse = (response: Response) => {
    const url = new URL(response.url());
    if (
      url.host === base.host &&
      url.pathname === "/api/v1/agents" &&
      response.request().method() === "GET"
    ) {
      answers.push({ at: Date.now() - opened, response });
    }
  };
  page.on("response", onResponse);
  const reads: RegistryAnswerRead[] = [];
  try {
    for (let next = 0; ; ) {
      const answer = answers[next];
      if (answer !== undefined && answer.at <= LOOK_MS) {
        next += 1;
        await answer.response.finished();
        await Bun.sleep(SETTLE_MS);
        const now = await readOptions(chooser);
        reads.push({ at: answer.at, options: now, status: answer.response.status() });
        continue;
      }
      const left = opened + LOOK_MS - Date.now();
      if (left <= 0) break;
      await Bun.sleep(Math.min(250, left));
    }
  } finally {
    page.off("response", onResponse);
  }
  facts.registryAnswers = reads;

  const filter = page.getByRole("combobox", { exact: true, name: WORDS.chooserFilter });
  // Whether the caret stood in the filter as New thread opened, for the judge's line alone: the
  // filter is focused either way, which moves nothing where the caret stands in it already.
  const caret = await focused(filter);
  await filter.focus({ timeout: WAIT_MS });
  await page.keyboard.press("Tab");
  facts.tab = { caret, ...(await focusAfter(page, box)) };

  // The Tab took the caret out of the filter, which may shut the chooser's list: wait, with the
  // bound every wait here takes, until the page shows the list or its trigger shut.
  const trigger = panel.locator('[data-agent-choice] [aria-haspopup="listbox"]');
  const shut = trigger.and(page.locator('[aria-expanded="false"]'));
  await chooser.or(shut).first().waitFor({ state: "visible", timeout: WAIT_MS });
  // The wait above settled the page on the list shown or its trigger shut; one count says which.
  if ((await chooser.count()) === 0) await trigger.click({ timeout: WAIT_MS });
  const option = chooser.getByRole("option").first();
  await shown(option, "the chooser's first option");
  const chosen = (await readOptions(chooser))[0]?.target ?? "";
  await option.click({ timeout: WAIT_MS });
  const lists = await until(
    () => chooser.count(),
    (count) => count === 0
  );
  facts.choice = { chosen, listShut: lists === 0, ...(await focusAfter(page, box)) };
}

// =============================================================================================
// The run
// =============================================================================================

const widths: WidthLook[] = [];
let stopped: string | undefined;
let browser: Browser | undefined;
try {
  browser = cdp === "" ? await chromium.launch() : await chromium.connectOverCDP(cdp);
  console.log(
    `Chromium ${browser.version()} ${cdp === "" ? "launched here" : `at ${cdp}`}: Threads of ${issueKey} on ${base.origin}, signed in as "${login}"`
  );
  for (const size of WINDOWS) {
    const look = await lookAt(browser, size);
    widths.push(look);
    if (look.stopped !== undefined) break;
  }
} catch (error) {
  stopped = reason(error);
} finally {
  await browser?.close().catch(() => undefined);
}
if (stopped === undefined) {
  const verdict = judge({ login, preview: base.origin, widths });
  for (const line of verdict.lines) console.log(line);
  process.exitCode = verdict.passed ? 0 : 1;
} else {
  process.exitCode = 1;
  console.log(`FAIL: the driver stopped: ${stopped}`);
}
