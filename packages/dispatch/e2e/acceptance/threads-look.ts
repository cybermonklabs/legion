/** `PREVIEW_URL=<preview> bun e2e/acceptance/threads-look.ts [issue key]`: the browser look of
 *  check c-production of Threads' reviewed design (dispatch://INFRA-6935, Verification v13;
 *  plan v26, Implementing 8 and "After the merge"). It looks at a preview of the merge commit,
 *  never at production: production's page signs a person in by a session cookie alone, which no
 *  agent's credential gives (dispatch://INFRA-6935/comment/bb1472ad-90ff-4059-b4dc-320330cdaa2a).
 *
 *  It opens `/issues/<key>/threads?issue_page=new` at 1440 × 900 and at 390 × 844 in one
 *  headless Chromium, each width in a browser context of its own, signed in by the preview's
 *  development sign-in (`signIn`, its one credential), and runs the assertions of "After the
 *  merge" at each width: the page answers 200 and signs in; Threads' root is the column's width
 *  within 1 px; the list takes the whole column; the bar above the list is `main`'s `ControlRow`,
 *  holding in its order the search box, the switch "Thread list", Filter, View and New thread as
 *  its main action at 1440, and at 390 its phone form with the choice that is on, and its count,
 *  in the name's place; the first row carries its kind word, its first line and its last
 *  activity; a press on it opens the record across the whole column with "Back to the list";
 *  "Back to the list" brings the list back with that row `aria-current="page"`; no request fails,
 *  the reads of the GitHub proxy (`/api/github/`) left out and each printed with its answer, since
 *  a preview's fake GitHub holds nothing of the repository (`counts`, decision
 *  dispatch://INFRA-6935/comment/8ed7cd67-c2ea-4415-9501-3a529bfe29c2); the page does not scroll
 *  sideways. At 1440 it also presses New thread and asserts that the issue's own agents stand
 *  first in the chooser (a `listbox` of `option`s); that each option keeps its place over 30 s
 *  while the shell reads the registry again, its order read at the open and again after each
 *  answer of `GET /api/v1/agents` in the 30 s, the rows of the first read in the first read's
 *  places each time, and no answer in the 30 s a failure; and that one Tab from the chooser's
 *  filter, and a choice, each put the focus in the message box. It types nothing in the box and
 *  sends nothing.
 *
 *  It writes nothing, whatever the page does: every browser context routes every request
 *  (`context.route`), lets a GET or a HEAD through, and answers any other method itself, a 204
 *  with an empty body, sending it nowhere. So the read mark the page sends once a record of a
 *  thread the reader wrote in has stood open for one second (`PUT /api/v1/me/threads/{id}/read`,
 *  content REC-14; the driver keeps the record open for `RECORD_MS`) never reaches the preview.
 *  It prints each request it answered so. A websocket is routed too: the live socket,
 *  `/ws/live`, whose upgrade is a GET and whose frames subscribe to reads, goes through; any
 *  other socket is kept in the browser, connected to nothing, and printed. Its last assertion is
 *  that no request other than a GET or a HEAD left the browser.
 *
 *  It prints one `PASS:` line per assertion, and a last line `all N assertions passed`, or the
 *  first failure as `FAIL: <assertion>: <what it read>`, which ends the run; it exits 0 only when
 *  every assertion passes, 1 on a failure, and 2 on an input it refuses. Its inputs:
 *  - `PREVIEW_URL`, the preview's address as the browser reaches it; it refuses the address of
 *    `DISPATCH_URL`, which names production;
 *  - `PREVIEW_LOGIN`, optional, the login the development sign-in signs in (`threads-look`);
 *  - `PREVIEW_CDP`, optional, the CDP address of a running Chromium it drives
 *    (`chromium.connectOverCDP`), such as the preview Job's own browser; unset, it launches
 *    Playwright's headless Chromium here;
 *  - the issue key, optional, its first argument (`SUBJECT`).
 *
 *  It is no Playwright row: no lane runs it. `e2e/acceptance/README.md` gives its command. */
import type { Agent, IssueCollaborators, IssueDetails } from "@legion/contracts";
import {
  type Browser,
  type BrowserContext,
  chromium,
  type Locator,
  type Page,
  type Request,
  type Response,
} from "@playwright/test";

import { CONTROL } from "../../web/src/components/control-names";

/** The issue the look opens: check c-production's own subject, the issue its run names
 *  (dispatch://INFRA-6935/artifact/verification-md check c-production), copied into the preview
 *  from production by the preview recipe. */
const SUBJECT = "INFRA-1196";

/** The two windows of the check, one column at a time in each, the column the page leaves being
 *  under 1,304 px (968 px at 1440 beside the Issue properties): the bar's form each draws, and
 *  whether the chooser's look runs there (Verification v13, c-production). */
const WINDOWS = [
  { bar: "wide", chooser: true, height: 900, width: 1440 },
  { bar: "phone", chooser: false, height: 844, width: 390 },
] as const;

/** How long the chooser's options are watched while the shell reads the registry again. */
const LOOK_MS = 30_000;

/** The longest the driver waits for one thing the page draws or one answer it reads. */
const WAIT_MS = 30_000;

/** How long after a registry answer the options are read again: the page's render of it. */
const SETTLE_MS = 500;

/** How long the opened record stays open: past the one second after which the page marks a
 *  thread the reader wrote in read (`PUT /api/v1/me/threads/{id}/read`, content REC-14), so such
 *  a mark meets the write fence. */
const RECORD_MS = 1_500;

/** The login the development sign-in signs in where `PREVIEW_LOGIN` names none: any login
 *  works on a preview, and this one says what signed in (the preview recipe). */
const DEFAULT_LOGIN = "threads-look";

/** The words the look reads, in the content decision's words (content v12; each line id names
 *  the line the word comes from). */
const WORDS = {
  backToList: "Back to the list", // PH-4
  chooserFilter: "Filter agents", // NEW-5
  chooserList: "Agent options", // NEW-4
  filter: /^Filter( · \d+)?$/, // SF-4
  messageBox: "Message", // NEW-17
  newThread: "New thread", // NEW-1
  search: "Search threads", // SF-2
  threadList: "Thread list", // CH-9
  threadOptions: "Thread options", // PH-2
  threads: "Threads", // TC-1
  view: "View", // SF-9
} as const;

/** A row's kind (ROW-1, MSG-1, NOTE-1, ASK-1): a kind word whole, "Message" for an untargeted
 *  root, or "Message to" and then the agent. */
const KIND_LINE =
  /^(Comment|Comment on text|Note|Question|Approval request|Decision|Message)$|^Message to \S/;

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
    "usage: PREVIEW_URL=<preview> [PREVIEW_LOGIN=<login>] [PREVIEW_CDP=<cdp address>] bun e2e/acceptance/threads-look.ts [issue key]"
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

// =============================================================================================
// What the run prints
// =============================================================================================

/** The assertions that passed so far. */
let passed = 0;

/** Set once the run's last line is printed, after which nothing else prints. */
let ended = false;

function say(line: string): void {
  if (!ended) console.log(line);
}

/** The run's last line, and nothing printed after it. */
function finish(line: string): void {
  ended = true;
  console.log(line);
}

/** An assertion that failed: its words and what the driver read. */
class Failed extends Error {}

/** The first line of what an error says. */
function reason(error: unknown): string {
  const text = error instanceof Error ? error.message : String(error);
  return text.split("\n")[0] ?? text;
}

/** Runs one assertion: `run` answers what it read where the assertion holds and throws what it
 *  read where it does not. A pass prints its line; a failure ends the run. */
async function check(what: string, run: () => Promise<string>): Promise<void> {
  let read: string;
  try {
    read = await run();
  } catch (error) {
    throw new Failed(`${what}: ${reason(error)}`);
  }
  passed += 1;
  say(`PASS: ${what}: ${read}`);
}

/** Where a request went, as a line names it: the path and query on the preview, the whole
 *  address elsewhere. */
function where(address: string): string {
  const url = new URL(address);
  return url.host === base.host ? `${url.pathname}${url.search}` : `${url.origin}${url.pathname}`;
}

// =============================================================================================
// The credential and the write fence
// =============================================================================================

/** The run's one credential: the preview's development sign-in, a GET that answers a redirect to
 *  `path` with the session cookie, which the browser then sends to the preview alone. No other
 *  credential goes anywhere, and no bearer token at all (decision
 *  dispatch://INFRA-6935/comment/bb1472ad-90ff-4059-b4dc-320330cdaa2a). Answers the page's own
 *  answer, after the redirect, and the sign-in's. */
async function signIn(
  page: Page,
  path: string
): Promise<{ readonly page: Response; readonly signIn: Response | null }> {
  const address = new URL("/auth/_dev/signin", base);
  address.searchParams.set("login", login);
  address.searchParams.set("next", path);
  const answer = await page.goto(address.href, { timeout: WAIT_MS, waitUntil: "domcontentloaded" });
  if (answer === null) throw new Error(`GET ${where(address.href)} drew no document`);
  let first = answer.request();
  for (let before = first.redirectedFrom(); before !== null; before = before.redirectedFrom()) {
    first = before;
  }
  return { page: answer, signIn: first === answer.request() ? null : await first.response() };
}

/** Every request the browser sent, in every context of the run. */
const sent: Request[] = [];

/** The requests the fence answered itself: none of them left the browser. */
const answeredHere = new Set<Request>();

/** The live sockets the fence let through, and the other sockets it kept in the browser. */
const socketsOut: string[] = [];
const socketsKept: string[] = [];

/** Puts the write fence on `context`, before its first page. */
async function fence(context: BrowserContext): Promise<void> {
  context.on("request", (request) => sent.push(request));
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
        answeredHere.add(request);
        say(`ANSWERED: ${method} ${where(request.url())} with a 204 here; it reached no server`);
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
        socketsOut.push(url.pathname);
        socket.connectToServer();
        return;
      }
      socketsKept.push(url.pathname);
      say(`KEPT: the websocket ${where(socket.url())} in the browser; it reached no server`);
    }
  );
}

/** The last assertion's reading: every request that left the browser was a GET or a HEAD. */
function fenceReading(): string {
  const left = sent.filter((request) => !answeredHere.has(request));
  const writes = left.filter((request) => !["GET", "HEAD"].includes(request.method()));
  if (writes.length > 0) {
    throw new Error(
      `${writes.length} left the browser: ${writes
        .slice(0, 5)
        .map((request) => `${request.method()} ${where(request.url())}`)
        .join(", ")}`
    );
  }
  return `${left.length} requests left the browser, each a GET or a HEAD, beside ${socketsOut.length} live sockets (GET /ws/live); answered here with a 204 and sent nowhere: ${answeredHere.size}; websockets kept in the browser: ${socketsKept.length}`;
}

/** Whether a request counts toward "no request fails": each request the browser sent, but a read
 *  of the preview's GitHub proxy (`/api/github/`). A preview's fake GitHub holds nothing of the
 *  repository, so a failure there says nothing about the merge
 *  (dispatch://INFRA-6935/comment/8ed7cd67-c2ea-4415-9501-3a529bfe29c2). Which requests count is
 *  check c-production's own decision, so this one predicate is where it changes. */
function counts(request: Request): boolean {
  const url = new URL(request.url());
  return !(url.host === base.host && url.pathname.startsWith("/api/github/"));
}

/** What one width's requests give "no request fails": each request that counts (`counts`) and
 *  fails, by a network failure other than a read the page itself cancels (`net::ERR_ABORTED`) or
 *  by an answer of 400 or more; and each request left out, printed with its answer. A request the
 *  fence answered itself is in neither. */
function watchFailures(context: BrowserContext): {
  readonly failures: string[];
  readonly leftOut: string[];
} {
  const failures: string[] = [];
  const leftOut: string[] = [];
  const note = (request: Request, answer: string, failed: boolean) => {
    if (answeredHere.has(request)) return;
    const line = `${request.method()} ${where(request.url())} ${answer}`;
    if (counts(request)) {
      if (failed) failures.push(line);
      return;
    }
    leftOut.push(line);
    say(`LEFT OUT of "no request fails": ${line}`);
  };
  context.on("requestfailed", (request) => {
    const error = request.failure()?.errorText ?? "";
    note(request, `failed: ${error}`, error !== "net::ERR_ABORTED");
  });
  context.on("response", (response) => {
    note(response.request(), `answered ${response.status()}`, response.status() >= 400);
  });
  return { failures, leftOut };
}

// =============================================================================================
// Reading the page
// =============================================================================================

/** Fails unless `locator` is drawn within `WAIT_MS`. */
async function shown(locator: Locator, what: string): Promise<void> {
  try {
    await locator.first().waitFor({ state: "visible", timeout: WAIT_MS });
  } catch {
    throw new Error(`${what} is not drawn within ${WAIT_MS / 1000} s`);
  }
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

/** A box on the page, which must be drawn. */
async function boxOf(
  locator: Locator,
  what: string
): Promise<{ height: number; width: number; x: number; y: number }> {
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} is not drawn`);
  return box;
}

/** The widths of the column the page leaves, of Threads' root and of its two columns. */
interface Widths {
  readonly column: number;
  readonly list: number | null;
  readonly record: number | null;
  readonly root: number;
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

/** What the page's sideways scroll read in one state. */
interface Sideways {
  readonly clientWidth: number;
  readonly innerWidth: number;
  readonly scrollWidth: number;
  readonly state: string;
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

/** One GET of the preview's API from the page, carrying the page's own sign-in. */
function readJson<T>(page: Page, path: string): Promise<T> {
  return page.evaluate(async (address) => {
    const answer = await fetch(address, { credentials: "same-origin" });
    if (!answer.ok) throw new Error(`GET ${address} answered ${answer.status}`);
    return await answer.json();
  }, path);
}

/** The options of the chooser's open list, in order, each by its address: the end of its id
 *  (`MultiSelect`'s `optionId`), with its name. */
interface ChooserOption {
  readonly name: string;
  readonly target: string;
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

/** Which of the chooser's addresses are the issue's own agents: the route's holder, the claim's
 *  holder and the issue's agents (spec R4), each by its session, a role the issue records, or the
 *  role its live session holds in the registry (the last session that lists a role holds it). */
function ownAgents(
  issue: IssueDetails,
  collaborators: IssueCollaborators,
  registry: readonly Agent[]
): { readonly own: (target: string) => boolean; readonly sessions: number } {
  const sessions = new Set<string>();
  if (issue.route_holder !== null) sessions.add(issue.route_holder);
  if (issue.claim?.actor.kind === "session") sessions.add(issue.claim.actor.id);
  const roles = new Set<string>();
  for (const agent of collaborators.agents ?? []) {
    sessions.add(agent.session_id);
    if (agent.legion !== null) roles.add(agent.legion.role_token);
  }
  const holders = new Map<string, string>();
  for (const agent of registry) {
    for (const role of agent.roles ?? []) holders.set(role, agent.session_id);
  }
  for (const [role, session] of holders) {
    if (sessions.has(session)) roles.add(role);
  }
  return {
    own: (target) =>
      target.startsWith("session:")
        ? sessions.has(target.slice("session:".length))
        : target.startsWith("role:") && roles.has(target.slice("role:".length)),
    sessions: sessions.size,
  };
}

// =============================================================================================
// The look at one width
// =============================================================================================

async function lookAt(browser: Browser, size: (typeof WINDOWS)[number]): Promise<void> {
  const at = `${size.width} px`;
  const context = await browser.newContext({
    serviceWorkers: "block",
    viewport: { height: size.height, width: size.width },
  });
  try {
    await fence(context);
    const requests = watchFailures(context);
    const page = await context.newPage();
    const sideways: Sideways[] = [];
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

    await check(`${at}: the page answers 200`, async () => {
      const answer = await signIn(page, path);
      const status = answer.page.status();
      const signedIn =
        answer.signIn === null
          ? "with no sign-in before it"
          : `after the development sign-in answered ${answer.signIn.status()}`;
      if (status !== 200) throw new Error(`GET ${path} answered ${status}, ${signedIn}`);
      return `GET ${where(answer.page.url())} answered 200, ${signedIn}`;
    });

    await check(`${at}: the page signs in`, async () => {
      const read = await whoami;
      if (read === null)
        throw new Error(`the page sent no GET /auth/whoami in ${WAIT_MS / 1000} s`);
      if (read.status() !== 200) {
        const body: unknown = await read.json().catch(() => null);
        const code =
          typeof body === "object" && body !== null && "code" in body
            ? ` ${String(body.code)}`
            : "";
        throw new Error(
          `GET /auth/whoami answered ${read.status()}${code}, so the page draws no signed-in view`
        );
      }
      const body: unknown = await read.json();
      const named =
        typeof body === "object" && body !== null && "login" in body ? String(body.login) : "";
      if (named !== login.toLowerCase()) {
        throw new Error(`GET /auth/whoami names "${named}", not the login signed in, "${login}"`);
      }
      return `GET /auth/whoami answered 200 naming the login the development sign-in signed in`;
    });

    const threads = page
      .locator("[data-issue-page]")
      .getByRole("region", { exact: true, name: WORDS.threads });
    const list = threads.locator("[data-thread-list]");
    const rows = list.locator("[data-thread-row]");

    await check(`${at}: Threads' root width equals the column's within 1 px`, async () => {
      await shown(threads, "the Threads view");
      await shown(rows, "the list's first row");
      const widths = await readWidths(page);
      if (widths.column === 0)
        throw new Error("the page draws no column [data-testid=issue-column]");
      if (Math.abs(widths.root - widths.column) > 1) {
        throw new Error(`Threads is ${widths.root} px in a column of ${widths.column} px`);
      }
      return `column ${widths.column} px, Threads ${widths.root} px`;
    });

    await check(`${at}: the list takes the whole column`, async () => {
      const widths = await readWidths(page);
      if (widths.record !== null)
        throw new Error(`a record column of ${widths.record} px is drawn`);
      if (widths.list === null || Math.abs(widths.list - widths.root) > 1) {
        throw new Error(`the list is ${widths.list ?? 0} px of Threads' ${widths.root} px`);
      }
      return `the list ${widths.list} px of Threads' ${widths.root} px, and no record column`;
    });
    sideways.push(await readSideways(page, "the list"));

    const bar = list.locator(`[data-control="${CONTROL.controlRow}"]`);
    const phoneBar = bar.locator("[data-threads-phone-bar]");
    if (size.bar === "wide") {
      await check(
        `${at}: the row of controls above the list is main's ControlRow holding the search box, the switch "${WORDS.threadList}", Filter, View and New thread as its main action, in that order`,
        () => expectWideBar(page, bar, phoneBar, rows)
      );
    } else {
      await check(
        `${at}: the row of controls above the list is main's ControlRow in its phone form, with the choice that is on and its count in the name's place`,
        () => expectPhoneBar(page, bar, phoneBar)
      );
    }

    const firstRow = rows.first();
    const id = (await firstRow.getAttribute("data-thread-row")) ?? "";
    await check(
      `${at}: the first row carries its kind word, its first line and its last activity`,
      async () => {
        const kind = await wordsOf(firstRow.locator("[data-thread-kind]").first());
        if (!KIND_LINE.test(kind)) throw new Error(`its kind reads "${kind}", no kind word`);
        const firstLine = await wordsOf(firstRow.locator("[data-thread-first-line]").first());
        if (firstLine === "") throw new Error("it draws no first line");
        const time = firstRow.locator("[data-thread-activity] time").first();
        const datetime = (await time.getAttribute("datetime")) ?? "";
        const age = await wordsOf(time);
        if (Number.isNaN(Date.parse(datetime)) || age === "") {
          throw new Error(`its last activity reads "${age}" at "${datetime}"`);
        }
        const kindWord = kind.startsWith("Message to ") ? "Message to and its agent" : kind;
        return `row ${id}: kind "${kindWord}", a first line of ${firstLine.length} characters, last activity "${age}" (${datetime})`;
      }
    );

    const backToList = threads.getByRole("button", { exact: true, name: WORDS.backToList });
    await check(
      `${at}: a press on the first row opens its record across the whole column with "${WORDS.backToList}"`,
      async () => {
        await firstRow.getByRole("link").click({ timeout: WAIT_MS });
        await shown(
          threads.locator(`[data-thread-main] [data-thread-record="${id}"]`),
          "its record"
        );
        await shown(backToList, `"${WORDS.backToList}"`);
        const widths = await readWidths(page);
        if (widths.list !== null) throw new Error(`the list stays beside it, ${widths.list} px`);
        if (widths.record === null || Math.abs(widths.record - widths.root) > 1) {
          throw new Error(`the record is ${widths.record ?? 0} px of Threads' ${widths.root} px`);
        }
        return `the record ${widths.record} px of Threads' ${widths.root} px, no list beside it, "${WORDS.backToList}" drawn`;
      }
    );
    await Bun.sleep(RECORD_MS);
    sideways.push(await readSideways(page, "the record"));

    await check(
      `${at}: "${WORDS.backToList}" brings the list back with that row aria-current="page"`,
      async () => {
        await backToList.click({ timeout: WAIT_MS });
        const row = list.locator(`[data-thread-row="${id}"]`);
        await shown(row, `row ${id}`);
        const link = row.getByRole("link");
        const current = await until(
          () => link.getAttribute("aria-current"),
          (value) => value === "page"
        );
        if (current !== "page") {
          throw new Error(`row ${id}'s link reads aria-current="${current ?? ""}"`);
        }
        return `row ${id}'s link reads aria-current="page"`;
      }
    );
    sideways.push(await readSideways(page, "the list again"));

    if (size.chooser) {
      await lookAtChooser(page, threads, bar, at);
      sideways.push(await readSideways(page, "New thread"));
    }

    await check(
      `${at}: no request fails (the GitHub proxy's reads, /api/github/, left out; a read the page cancels itself, net::ERR_ABORTED, no failure)`,
      async () => {
        const { failures, leftOut } = requests;
        if (failures.length > 0) {
          throw new Error(
            `${failures.length} failed: ${failures.slice(0, 5).join("; ")}${failures.length > 5 ? "; …" : ""}`
          );
        }
        return `every request it counts answered under 400; left out: ${leftOut.length}`;
      }
    );

    await check(`${at}: the page does not scroll sideways`, async () => {
      const wide = sideways.find(
        (reading) => reading.innerWidth !== size.width || reading.scrollWidth > reading.clientWidth
      );
      if (wide !== undefined) {
        throw new Error(
          `with ${wide.state} the page is ${wide.scrollWidth} px wide in a ${wide.clientWidth} px window of ${wide.innerWidth} px`
        );
      }
      return sideways
        .map((reading) => `${reading.state} ${reading.scrollWidth} of ${reading.clientWidth} px`)
        .join(", ");
    });
  } finally {
    await context.close().catch(() => undefined);
  }
}

/** The bar at 1440: `main`'s `ControlRow` above the rows, holding the search box, the switch,
 *  Filter, View and New thread, in that order from the left, New thread its one action, drawn
 *  filled as the page's main action. */
async function expectWideBar(
  page: Page,
  bar: Locator,
  phoneBar: Locator,
  rows: Locator
): Promise<string> {
  const count = await bar.count();
  if (count !== 1) throw new Error(`the list holds ${count} ControlRow`);
  if ((await phoneBar.count()) > 0) throw new Error("the bar draws its phone form");
  const control = (name: string) => bar.locator(`[data-control="${name}"]`);
  const newThread = control(CONTROL.barAction).and(
    page.getByRole("button", { exact: true, name: WORDS.newThread })
  );
  const parts: readonly (readonly [string, Locator])[] = [
    [
      "the search box",
      control(CONTROL.searchBox).and(
        page.getByRole("searchbox", { exact: true, name: WORDS.search })
      ),
    ],
    [
      `the switch "${WORDS.threadList}"`,
      control(CONTROL.segmentedControl).and(
        page.getByRole("group", { exact: true, name: WORDS.threadList })
      ),
    ],
    ["Filter", control(CONTROL.panelTrigger).and(page.getByRole("button", { name: WORDS.filter }))],
    [
      "View",
      control(CONTROL.displayMenu).and(page.getByRole("button", { exact: true, name: WORDS.view })),
    ],
    ["New thread", newThread],
  ];
  const placed: [string, number][] = [];
  for (const [name, part] of parts) {
    const found = await part.count();
    if (found !== 1) throw new Error(`the bar holds ${found} of ${name}`);
    placed.push([name, (await boxOf(part, name)).x]);
  }
  const order = [...placed].sort((one, other) => one[1] - other[1]).map(([name]) => name);
  if (order.join() !== parts.map(([name]) => name).join()) {
    throw new Error(`from the left the bar holds ${order.join(", ")}`);
  }
  const actions = await control(CONTROL.barAction).count();
  if (actions !== 1) throw new Error(`the bar holds ${actions} actions, not New thread alone`);
  const fill = await newThread.evaluate((element) => getComputedStyle(element).backgroundColor);
  if (fill === "transparent" || fill === "rgba(0, 0, 0, 0)") {
    throw new Error("New thread is drawn quiet, not filled as the page's main action");
  }
  const barBox = await boxOf(bar, "the bar");
  const rowBox = await boxOf(rows.first(), "the first row");
  if (barBox.y + barBox.height > rowBox.y + 0.5)
    throw new Error("the bar does not stand above the rows");
  return `from the left at x ${placed.map(([, x]) => Math.round(x)).join(", ")}; New thread the bar's one action, filled (${fill})`;
}

/** The bar at 390: `main`'s `ControlRow` in its phone form, whose name place holds the choice
 *  that is on, with its count, as the switch in "Thread options" marks it pressed. */
async function expectPhoneBar(page: Page, bar: Locator, phoneBar: Locator): Promise<string> {
  const count = await bar.count();
  if (count !== 1) throw new Error(`the list holds ${count} ControlRow`);
  await shown(phoneBar, "the bar's phone form");
  const choice = phoneBar.locator("[data-threads-phone-choice]");
  await shown(choice, "the phone form's name place");
  const named = await wordsOf(choice);
  const options = phoneBar.getByRole("button", { exact: true, name: WORDS.threadOptions });
  const newThread = phoneBar
    .locator(`[data-control="${CONTROL.barAction}"]`)
    .and(page.getByRole("button", { exact: true, name: WORDS.newThread }));
  for (const [name, part] of [
    [WORDS.threadOptions, options],
    [WORDS.newThread, newThread],
  ] as const) {
    if ((await part.count()) !== 1) throw new Error(`the phone form holds no "${name}"`);
  }
  const choiceBox = await boxOf(choice, "the name place");
  const optionsBox = await boxOf(options, WORDS.threadOptions);
  if (choiceBox.x > optionsBox.x) throw new Error("the name place does not lead the phone form");
  await options.click({ timeout: WAIT_MS });
  const panel = page.getByRole("dialog", { exact: true, name: WORDS.threadOptions });
  await shown(panel, `the panel "${WORDS.threadOptions}"`);
  const pressed = panel
    .getByRole("group", { exact: true, name: WORDS.threadList })
    .locator('button[aria-pressed="true"]');
  const on = (await pressed.count()) === 1 ? await wordsOf(pressed) : "";
  await page.keyboard.press("Escape");
  if (
    (await until(
      () => panel.count(),
      (open) => open === 0
    )) !== 0
  ) {
    throw new Error(`Escape does not shut the panel "${WORDS.threadOptions}"`);
  }
  if (on === "") throw new Error(`the panel's switch "${WORDS.threadList}" marks no choice on`);
  if (named !== on) {
    throw new Error(`the name place reads "${named}" where the switch marks "${on}" on`);
  }
  return `the name place reads "${named}", the choice the switch marks on, before "${WORDS.threadOptions}" and New thread`;
}

/** New thread's chooser at 1440: the issue's own agents first; each option in its place over
 *  30 s of the shell's registry reads; one Tab from the filter, and a choice, each to the box. */
async function lookAtChooser(
  page: Page,
  threads: Locator,
  bar: Locator,
  at: string
): Promise<void> {
  // The issue's agents and the registry, read through the page's own sign-in before New thread
  // opens, so that no read of the driver's falls in the 30 s look.
  const issue = await readJson<IssueDetails>(page, `/api/v1/issues/${issueKey}`);
  const collaborators = await readJson<IssueCollaborators>(
    page,
    `/api/v1/issues/${issueKey}/collaborators`
  );
  const registry = await readJson<Agent[]>(page, "/api/v1/agents");
  const { own, sessions } = ownAgents(issue, collaborators, registry);

  const panel = threads.locator("[data-new-thread]");
  const chooser = page.getByRole("listbox", { exact: true, name: WORDS.chooserList });
  const box = panel
    .locator('[data-thread-box="new"]')
    .getByRole("textbox", { exact: true, name: WORDS.messageBox });
  let first: ChooserOption[] = [];

  await check(`${at}: the issue's own agents stand first in New thread's chooser`, async () => {
    await bar
      .locator(`[data-control="${CONTROL.barAction}"]`)
      .and(page.getByRole("button", { exact: true, name: WORDS.newThread }))
      .click({ timeout: WAIT_MS });
    await shown(panel, "New thread");
    await shown(chooser.getByRole("option"), "the chooser's first option");
    first = await settled("the chooser's options", () => readOptions(chooser));
    const owned = first.map((option) => own(option.target));
    const count = owned.filter(Boolean).length;
    if (count === 0) {
      throw new Error(
        `none of its ${first.length} options is one of the issue's ${sessions} agents`
      );
    }
    const stray = owned.indexOf(false);
    if (stray >= 0 && stray < owned.lastIndexOf(true)) {
      throw new Error(
        `option ${stray + 1} (${first[stray]?.target}) is no agent of the issue, and stands before option ${owned.lastIndexOf(true) + 1} (${first[owned.lastIndexOf(true)]?.target}), which is`
      );
    }
    return count === first.length
      ? `all ${count} options are the issue's own agents`
      : `options 1 to ${count} of ${first.length} are the issue's own agents, the ${first.length - count} others after them`;
  });

  await check(
    `${at}: each option keeps its place over 30 s while the shell reads the registry again`,
    async () => {
      const answers: { readonly at: number; readonly response: Response }[] = [];
      const opened = Date.now();
      const onResponse = (response: Response) => {
        const url = new URL(response.url());
        if (
          url.host === base.host &&
          url.pathname === "/api/v1/agents" &&
          response.request().method() === "GET" &&
          response.status() < 400
        ) {
          answers.push({ at: Date.now() - opened, response });
        }
      };
      page.on("response", onResponse);
      const read: number[] = [];
      let added = 0;
      try {
        for (let next = 0; ; ) {
          const answer = answers[next];
          if (answer !== undefined && answer.at <= LOOK_MS) {
            next += 1;
            await answer.response.finished();
            await Bun.sleep(SETTLE_MS);
            const now = await readOptions(chooser);
            const moved = first.findIndex((option, place) => now[place]?.target !== option.target);
            if (moved >= 0) {
              throw new Error(
                `after the answer of GET /api/v1/agents at ${(answer.at / 1000).toFixed(1)} s, option ${moved + 1} is ${now[moved]?.target ?? "gone"} where the open read ${first[moved]?.target}`
              );
            }
            added = now.length - first.length;
            read.push(answer.at);
            continue;
          }
          const left = opened + LOOK_MS - Date.now();
          if (left <= 0) break;
          await Bun.sleep(Math.min(250, left));
        }
      } finally {
        page.off("response", onResponse);
      }
      if (read.length === 0) {
        throw new Error(`no GET /api/v1/agents answered in the ${LOOK_MS / 1000} s`);
      }
      return `the order of its ${first.length} options, read at the open and again after each of the ${read.length} answers of GET /api/v1/agents in ${LOOK_MS / 1000} s (at ${read.map((ms) => `${(ms / 1000).toFixed(1)} s`).join(", ")}), equals the first${added > 0 ? `, with ${added} agents the registry added after them` : ""}`;
    }
  );

  await check(
    `${at}: one Tab from the chooser's filter puts the focus in the message box`,
    async () => {
      const filter = page.getByRole("combobox", { exact: true, name: WORDS.chooserFilter });
      const caret = await focused(filter);
      if (!caret) await filter.focus({ timeout: WAIT_MS });
      await page.keyboard.press("Tab");
      if (!(await until(() => focused(box), Boolean))) {
        throw new Error(`the focus is on ${await focusOf(page)}`);
      }
      const words = await box.inputValue();
      if (words !== "") throw new Error(`the box holds ${words.length} characters`);
      return `${caret ? "from the caret New thread opened with" : "from the filter the driver focused"}, the empty box "${WORDS.messageBox}" holds the focus`;
    }
  );

  await check(`${at}: a choice in the chooser puts the focus in the message box`, async () => {
    if ((await chooser.count()) === 0) {
      await panel
        .locator('[data-agent-choice] [aria-haspopup="listbox"]')
        .click({ timeout: WAIT_MS });
    }
    const option = chooser.getByRole("option").first();
    await shown(option, "the chooser's first option");
    const chosen = (await readOptions(chooser))[0];
    await option.click({ timeout: WAIT_MS });
    if (
      (await until(
        () => chooser.count(),
        (left) => left === 0
      )) !== 0
    ) {
      throw new Error("the chooser's list stays open");
    }
    if (!(await until(() => focused(box), Boolean))) {
      throw new Error(`the focus is on ${await focusOf(page)}`);
    }
    const words = await box.inputValue();
    if (words !== "") throw new Error(`the box holds ${words.length} characters`);
    return `option 1 (${chosen?.target ?? ""}) chosen, the list shut, and the empty box "${WORDS.messageBox}" holds the focus`;
  });
}

// =============================================================================================
// The run
// =============================================================================================

let browser: Browser | undefined;
try {
  browser = cdp === "" ? await chromium.launch() : await chromium.connectOverCDP(cdp);
  say(
    `Chromium ${browser.version()} ${cdp === "" ? "launched here" : `at ${cdp}`}: Threads of ${issueKey} on ${base.origin}, signed in as "${login}"`
  );
  for (const size of WINDOWS) await lookAt(browser, size);
  await check("no request other than a GET or a HEAD left the browser", async () => fenceReading());
  finish(`all ${passed} assertions passed`);
} catch (error) {
  process.exitCode = 1;
  finish(
    `FAIL: ${error instanceof Failed ? error.message : `the driver stopped: ${reason(error)}`}`
  );
} finally {
  await browser?.close().catch(() => undefined);
}
