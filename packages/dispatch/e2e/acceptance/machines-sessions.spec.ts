import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import {
  type APIRequestContext,
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  test,
} from "@playwright/test";

// One test per case of INFRA-9380's v-access (a) and v-access-suspended (b) to (e). Each case
// reports on its own. A case whose input the fixture does not name, or whose session is not in the
// state the case needs, is skipped with a reason that starts with UNKNOWN: it never passes.

const CONTROL_MACHINE = "control-devpods";
const HOUR_MS = 3_600_000;
const RUNNING_GROUPS = /^(active|idle|needs-you|quiet)$/;
const ANSWER_MS = 120_000;

type Session = { id: string; title: string };
type Fixture = {
  machine: string;
  running?: [Session, Session, Session];
  control?: Session & { wait_minutes?: number };
  suspended?: Session;
  long_suspended?: Session & {
    link: string;
    suspended_since: string;
    mark_after_restore?: unknown;
    presence_gone_at?: string;
  };
  turned_private?: Session & {
    project: string;
    suspended_since?: string;
    read_public_at?: string;
    made_private_at?: string;
  };
  unreadable_projects?: Session & { owner?: string };
  second_viewer_storage_state?: string;
};
type Agent = {
  session_id: string;
  title: string;
  host: string;
  machine_label?: string;
  state: string;
  last_seen?: number | null;
  suspended_since?: string;
};

function unknown(reason: string): never {
  console.log(`UNKNOWN: ${reason}`);
  test.skip(true, `UNKNOWN: ${reason}`);
  throw new Error(reason);
}

function isSession(value: unknown): value is Session {
  return (
    typeof value === "object" &&
    value !== null &&
    "id" in value &&
    typeof value.id === "string" &&
    /^[\w.-]+$/.test(value.id) &&
    "title" in value &&
    typeof value.title === "string" &&
    value.title !== ""
  );
}

function isAgent(value: unknown): value is Agent {
  return (
    typeof value === "object" &&
    value !== null &&
    "session_id" in value &&
    typeof value.session_id === "string" &&
    "state" in value &&
    typeof value.state === "string"
  );
}

// The owner's mark of a session, as the person copied it from the marks store.
function isMark(value: unknown): value is { state: string; at: string } {
  return (
    typeof value === "object" &&
    value !== null &&
    "state" in value &&
    typeof value.state === "string" &&
    "at" in value &&
    typeof value.at === "string"
  );
}

// A time the fixture or the registry records, or NaN where it records none.
function recordedTime(value: unknown): number {
  return typeof value === "string" ? Date.parse(value) : Number.NaN;
}

// The origin of the deployment under test, from the config's baseURL.
function configuredOrigin(): string {
  const { baseURL } = test.info().project.use;
  if (baseURL === undefined)
    throw new Error("Set DISPATCH_MACHINES_URL to the deployment's origin");
  return new URL(baseURL).origin;
}

// A page the test acts on must be on the deployment under test, not on an origin a redirect
// reached.
function expectConfiguredOrigin(page: Page, what: string): void {
  const origin = configuredOrigin();
  expect(new URL(page.url()).origin, `${what} must be at ${origin}`).toBe(origin);
}

// The login of the person a viewer is signed in as, from GET /auth/whoami, or undefined where the
// answer names no signed-in person.
async function signedInAs(request: APIRequestContext): Promise<string | undefined> {
  const response = await request.get("/auth/whoami", { maxRedirects: 0 });
  if (response.status() !== 200) return undefined;
  const body: unknown = await response.json();
  return typeof body === "object" &&
    body !== null &&
    "kind" in body &&
    body.kind === "user" &&
    "login" in body &&
    typeof body.login === "string" &&
    body.login !== ""
    ? body.login
    : undefined;
}

function readFixture(): Fixture {
  const path = process.env.DISPATCH_MACHINES_FIXTURE;
  if (!path) unknown("DISPATCH_MACHINES_FIXTURE is unset, so no case has sessions to read");
  const fixture = JSON.parse(readFileSync(path, "utf8")) as Fixture;
  if (
    typeof fixture.machine !== "string" ||
    !/^[\w.-]+-devpods$/.test(fixture.machine) ||
    fixture.machine === CONTROL_MACHINE
  ) {
    throw new Error(
      `The fixture's machine must be the person's <owner>-devpods, not ${CONTROL_MACHINE}`
    );
  }
  if (fixture.running !== undefined && fixture.running.length !== 3) {
    throw new Error("The fixture's running list must name three sessions");
  }
  const named = [
    ...(fixture.running ?? []),
    fixture.control,
    fixture.suspended,
    fixture.long_suspended,
    fixture.turned_private,
    fixture.unreadable_projects,
  ].filter((session) => session !== undefined);
  if (!named.every(isSession)) {
    throw new Error("Each session of the fixture must carry an id ([A-Za-z0-9_.-]) and a title");
  }
  if (new Set(named.map(({ id }) => id)).size !== named.length) {
    throw new Error("The fixture must name each session once");
  }
  const long = fixture.long_suspended;
  if (
    long !== undefined &&
    (long.link !== liveLink(long.id) || Number.isNaN(Date.parse(long.suspended_since)))
  ) {
    throw new Error(
      `long_suspended must carry the link recorded when it was suspended (${liveLink(long.id)}) and its suspended_since`
    );
  }
  if (
    fixture.turned_private !== undefined &&
    !/^[A-Z][A-Z0-9]*$/.test(fixture.turned_private.project)
  ) {
    throw new Error("turned_private must name the project key its session's token names");
  }
  const wait = fixture.control?.wait_minutes;
  if (wait !== undefined && !(Number.isFinite(wait) && wait > 0)) {
    throw new Error("control.wait_minutes must be a positive number of minutes");
  }
  return fixture;
}

function liveLink(id: string): string {
  return `/agents/${encodeURIComponent(id)}/live`;
}

async function readAgents(request: APIRequestContext): Promise<Agent[]> {
  const response = await request.get("/api/v1/agents", { maxRedirects: 0 });
  expect(response.status(), "Read the registry as a signed-in person on this Dispatch").toBe(200);
  const body: unknown = await response.json();
  if (!Array.isArray(body) || !body.every(isAgent)) {
    throw new Error("The registry must return a list of sessions, each with its id and state");
  }
  return body;
}

async function listed(request: APIRequestContext, id: string): Promise<Agent | undefined> {
  const hits = (await readAgents(request)).filter((row) => row.session_id === id);
  expect(hits.length, `The registry must list ${id} at most once`).toBeLessThanOrEqual(1);
  return hits[0];
}

// What a viewer reads of a project's access: its visibility where the viewer can read the project,
// "unreadable" where Dispatch answers 404 (the project list names projects a viewer cannot read,
// so it cannot tell), or the status of any other answer.
async function projectAccess(request: APIRequestContext, project: string): Promise<string> {
  const response = await request.get(`/api/v1/projects/${encodeURIComponent(project)}/access`, {
    maxRedirects: 0,
  });
  if (response.status() === 404) return "unreadable";
  if (response.status() !== 200) return `answered ${response.status()}`;
  const body: unknown = await response.json();
  return typeof body === "object" &&
    body !== null &&
    "visibility" in body &&
    typeof body.visibility === "string"
    ? body.visibility
    : "answered without a visibility";
}

function sessionRow(page: Page, id: string): Locator {
  return page.locator(`[data-testid="machine-outside-session"][data-agent="${id}"]`);
}

// Waits until the Machines page has drawn the registry: its host list, or its empty state.
async function openMachines(page: Page): Promise<void> {
  await page.goto("/machines");
  await expect(page.getByRole("heading", { name: "Machines", exact: true })).toBeVisible();
  const drawn = page
    .getByTestId("machine-list")
    .or(page.getByText("No agent is connected, so no machine is listed.", { exact: true }));
  await expect(page.getByTestId("machines-page").locator(drawn)).toBeVisible();
  expectConfiguredOrigin(page, "The Machines page");
}

// The hosts the Machines page lists.
async function machineNames(page: Page): Promise<string[]> {
  await openMachines(page);
  const names: string[] = [];
  for (const row of await page.locator('[data-testid="machine-row"]').all()) {
    names.push((await row.getAttribute("data-machine")) ?? "");
  }
  return names;
}

async function openMachine(page: Page, machine: string): Promise<void> {
  await openMachines(page);
  const row = page.locator(`[data-testid="machine-row"][data-machine="${machine}"]`);
  await expect(row, `The Machines page must list the host ${machine}`).toHaveCount(1);
  await row.getByRole("link").click();
  await expect(page.getByTestId("machine-page")).toHaveAttribute("data-machine", machine);
  await expect(page.getByRole("heading", { name: machine, exact: true })).toBeVisible();
  expectConfiguredOrigin(page, `The page of ${machine}`);
}

// The rows of a host's page, or none where the Machines page lists no such host.
async function expectNotOnMachine(page: Page, machine: string, id: string): Promise<void> {
  await openMachines(page);
  const row = page.locator(`[data-testid="machine-row"][data-machine="${machine}"]`);
  if ((await row.count()) === 0) return;
  await row.getByRole("link").click();
  await expect(page.getByTestId("machine-page")).toHaveAttribute("data-machine", machine);
  expectConfiguredOrigin(page, `The page of ${machine}`);
  await expect(sessionRow(page, id), `${id} must not show under ${machine}`).toHaveCount(0);
}

async function checkRow(page: Page, session: Session, suspended: boolean): Promise<Locator> {
  const row = sessionRow(page, session.id);
  const link = row.getByRole("link", { name: session.title, exact: true });
  await expect(link).toBeVisible();
  await expect(link).toHaveAttribute("href", liveLink(session.id));
  const state = row.getByTestId("machine-outside-session-state");
  if (suspended) {
    await expect(state).toHaveAttribute("data-state", "suspended");
    await expect(state).toContainText("Suspended since");
  } else {
    await expect(state).toHaveAttribute("data-state", RUNNING_GROUPS);
    await expect(row.getByTestId("agent-unresponsive")).toHaveCount(0);
  }
  return link;
}

// Sends one message with a fresh identifier from the session's page and waits for an answer that
// carries it: an assistant turn of the session or its reply through Dispatch.
async function sendAndAwaitAnswer(
  page: Page,
  link: Locator,
  id: string,
  wakes: boolean
): Promise<void> {
  await link.click();
  const origin = configuredOrigin();
  await expect(page, `${id}'s page must open at ${origin}`).toHaveURL(
    new URL(liveLink(id), origin).href
  );
  const path = `/api/v1/agents/${encodeURIComponent(id)}/messages`;
  const nonce = randomUUID();
  const composer = page.getByTestId("agent-composer");
  await composer
    .locator("textarea")
    .fill(`Reply with only the word machines, then one space, then this identifier: ${nonce}`);
  const [sent] = await Promise.all([
    page.waitForResponse((response) => {
      const url = new URL(response.url());
      return (
        url.origin === origin && url.pathname === path && response.request().method() === "POST"
      );
    }),
    composer.getByRole("button", { name: "Send" }).click(),
  ]);
  expect(sent.ok(), `Sending to ${id} returned ${sent.status()}`).toBe(true);
  if (wakes) {
    await expect
      .poll(async () => (await listed(page.request, id))?.state, {
        message: `The message must wake ${id}`,
        timeout: ANSWER_MS,
      })
      .toBe("live");
  }
  const answer = page
    .getByTestId("agent-thread")
    .getByTestId("agent-message-assistant")
    .or(page.getByTestId("agent-thread").getByTestId("agent-dispatch-reply"))
    .filter({ hasText: nonce });
  await expect(answer.first(), `${id} must answer the message that carries ${nonce}`).toBeVisible({
    timeout: ANSWER_MS,
  });
}

async function viewer(browser: Browser, storageState: string): Promise<BrowserContext> {
  const { baseURL } = test.info().project.use;
  return browser.newContext({ baseURL, storageState });
}

async function requireSuspended(request: APIRequestContext, session: Session): Promise<Agent> {
  const row = await listed(request, session.id);
  expect(row, `Dispatch must list ${session.id} (${session.title}) to its person`).toBeDefined();
  if (row === undefined) throw new Error("unreachable");
  if (row.state !== "suspended") {
    unknown(`${session.id} is ${row.state}, not suspended; suspend it and run this case again`);
  }
  expect(row.title).toBe(session.title);
  return row;
}

async function checkHiddenFrom(second: BrowserContext, machine: string, id: string): Promise<void> {
  const page = await second.newPage();
  expect(
    await listed(page.request, id),
    `The second viewer's registry must not list ${id}`
  ).toBeUndefined();
  await expectNotOnMachine(page, machine, id);
}

test.beforeEach(() => {
  if (!process.env.DISPATCH_MACHINES_URL || !process.env.DISPATCH_MACHINES_STORAGE_STATE) {
    throw new Error(
      "Set DISPATCH_MACHINES_URL and DISPATCH_MACHINES_STORAGE_STATE from a person's Dispatch sign-in"
    );
  }
});

test("a-control: a session restarted with machine label control-devpods moves to that host and back @running", async ({
  page,
}) => {
  const fixture = readFixture();
  const control = fixture.control ?? unknown("the fixture names no control session");
  const waitMs = (control.wait_minutes ?? 20) * 60_000;
  test.setTimeout(waitMs + 240_000);

  await test.step(`under ${CONTROL_MACHINE}, not under ${fixture.machine}`, async () => {
    const row = await listed(page.request, control.id);
    expect(row, `Dispatch must list the control session ${control.id}`).toBeDefined();
    if (row?.machine_label !== CONTROL_MACHINE) {
      unknown(
        `${control.id} reports machine label ${row?.machine_label ?? "(none)"}; restart it with ` +
          `its machine label set to ${CONTROL_MACHINE} and run this case again`
      );
    }
    if (row.state !== "live") {
      unknown(`${control.id} is ${row.state}, not running; start it and run this case again`);
    }
    await openMachine(page, CONTROL_MACHINE);
    await checkRow(page, control, false);
    await expectNotOnMachine(page, fixture.machine, control.id);
  });

  await test.step(`set back, under ${fixture.machine} again`, async () => {
    console.log(
      `a-control: step 1 passed. Restart ${control.id} with its default machine label now; ` +
        `this case waits ${waitMs / 60_000} minutes for the registry to report ${fixture.machine}.`
    );
    const deadline = Date.now() + waitMs;
    let row: Agent | undefined;
    while (Date.now() < deadline) {
      row = await listed(page.request, control.id);
      if (row?.machine_label === fixture.machine && row.state === "live") break;
      await page.waitForTimeout(5_000);
    }
    if (row?.machine_label !== fixture.machine || row.state !== "live") {
      unknown(
        `${control.id} still reports machine label ${row?.machine_label ?? "(none)"} after ` +
          `${waitMs / 60_000} minutes; step 2 of the control did not run`
      );
    }
    await openMachine(page, fixture.machine);
    await checkRow(page, control, false);
    await expectNotOnMachine(page, CONTROL_MACHINE, control.id);
  });
});

test("a-grouping: one host, the person's <owner>-devpods, lists the three running sessions @running", async ({
  page,
}) => {
  const fixture = readFixture();
  const running = fixture.running ?? unknown("the fixture names no three running sessions");
  const rows = await readAgents(page.request);
  for (const session of running) {
    const hits = rows.filter((row) => row.session_id === session.id);
    expect(hits, `The registry must list ${session.id} exactly once`).toHaveLength(1);
    expect(hits[0].title).toBe(session.title);
    expect(hits[0].machine_label, `${session.id}'s machine label`).toBe(fixture.machine);
    if (hits[0].state !== "live") unknown(`${session.id} is ${hits[0].state}, not running`);
  }
  // Each of the three shows under its host alone. Other sessions and other hosts may show.
  const hosts = await machineNames(page);
  expect(
    hosts.filter((host) => host === fixture.machine),
    `The Machines page must list the host ${fixture.machine} once`
  ).toHaveLength(1);
  for (const host of hosts.filter((name) => name !== fixture.machine)) {
    await openMachine(page, host);
    for (const session of running) {
      await expect(
        sessionRow(page, session.id),
        `${session.id} must not show under ${host}`
      ).toHaveCount(0);
    }
  }
  await openMachine(page, fixture.machine);
  for (const session of running) await checkRow(page, session, false);
});

test("a-message: a message sent from Dispatch to a running session is answered @running", async ({
  page,
}) => {
  const fixture = readFixture();
  const [session] = fixture.running ?? unknown("the fixture names no running session");
  const row = await listed(page.request, session.id);
  expect(row, `Dispatch must list ${session.id}`).toBeDefined();
  if (row?.state !== "live") unknown(`${session.id} is ${row?.state}, not running`);
  await openMachine(page, fixture.machine);
  const link = await checkRow(page, session, false);
  await sendAndAwaitAnswer(page, link, session.id, false);
});

test("b-suspended: a suspended session is listed as suspended, and a message wakes it and is answered @suspended", async ({
  page,
}) => {
  const fixture = readFixture();
  const session = fixture.suspended ?? unknown("the fixture names no suspended session");
  await requireSuspended(page.request, session);
  await openMachine(page, fixture.machine);
  const link = await checkRow(page, session, true);
  await sendAndAwaitAnswer(page, link, session.id, true);
});

test("c-long-suspended: a session suspended over 1 hour after its Envoy presence ended keeps its entry and link, and a message wakes it @suspended", async ({
  page,
}) => {
  const fixture = readFixture();
  const session = fixture.long_suspended ?? unknown("the fixture names no prepared session");
  const recorded = Date.parse(session.suspended_since);
  if (Date.now() - recorded <= HOUR_MS) {
    unknown(`${session.id} was suspended at ${session.suspended_since}, not over 1 hour ago`);
  }
  // The test cannot read the owner's marks or Envoy's presence. The person records both after the
  // restore; without them, a missing or changed entry cannot tell a suspension the restore lost
  // from a Dispatch that dropped the entry.
  const mark = session.mark_after_restore;
  if (!isMark(mark)) {
    unknown(
      `the fixture records no owner's mark of ${session.id} read after the restore ` +
        "(long_suspended.mark_after_restore)"
    );
  }
  if (mark.state !== "stands" || recordedTime(mark.at) !== recorded) {
    unknown(
      `the owner's mark of ${session.id} read after the restore is ${mark.state} at ${mark.at}, ` +
        `not standing at the recorded ${session.suspended_since}: the prepared session did not stay suspended`
    );
  }
  const presenceGone = recordedTime(session.presence_gone_at);
  if (!(presenceGone >= recorded && presenceGone <= Date.now())) {
    unknown(
      `the fixture records no time after the suspend at which Envoy held no presence of ${session.id} ` +
        `(long_suspended.presence_gone_at ${session.presence_gone_at ?? "(none)"})`
    );
  }
  const row = await listed(page.request, session.id);
  expect(
    row,
    `Dispatch must still list ${session.id} from the owner's record; a list built from Envoy presence alone drops it`
  ).toBeDefined();
  if (row === undefined) throw new Error("unreachable");
  if (row.last_seen && (row.last_seen > presenceGone || Date.now() - row.last_seen <= HOUR_MS)) {
    unknown(
      `Envoy last saw ${session.id} at ${new Date(row.last_seen).toISOString()}, after the ` +
        `recorded end of its presence or within the hour`
    );
  }
  expect(row.state, `${session.id}'s registry state while the owner's mark stands`).toBe(
    "suspended"
  );
  expect(
    recordedTime(row.suspended_since),
    `${session.id} reads suspended since ${row.suspended_since ?? "(none)"}, not the recorded ${session.suspended_since}`
  ).toBe(recorded);
  expect(row.title).toBe(session.title);
  await openMachine(page, fixture.machine);
  const link = await checkRow(page, session, true);
  await expect(link).toHaveAttribute("href", session.link);
  await sendAndAwaitAnswer(page, link, session.id, true);
});

test("d-turned-private: a suspended session whose project turned private shows to a viewer with access and to no viewer without @suspended", async ({
  browser,
  page,
}) => {
  const fixture = readFixture();
  const session =
    fixture.turned_private ??
    unknown("the fixture names no session of a project that turned private");
  const secondState =
    fixture.second_viewer_storage_state ??
    unknown("the fixture names no second viewer's sign-in state");
  // The test reads the project's access now, not when the session suspended. The person records
  // the order: the suspend, a read of the project as public after it, then the change to private.
  // A project made private before the suspend is not case (d).
  const suspendedAt = recordedTime(session.suspended_since);
  const publicAt = recordedTime(session.read_public_at);
  const privateAt = recordedTime(session.made_private_at);
  if (!(suspendedAt <= publicAt && publicAt < privateAt && privateAt <= Date.now())) {
    unknown(
      `the fixture records no suspend of ${session.id}, then a read of ${session.project} as public, ` +
        `then its change to private, in that order (turned_private.suspended_since ` +
        `${session.suspended_since ?? "(none)"}, read_public_at ${session.read_public_at ?? "(none)"}, ` +
        `made_private_at ${session.made_private_at ?? "(none)"})`
    );
  }
  const second = await viewer(browser, secondState);
  try {
    const own = await projectAccess(page.request, session.project);
    if (own !== "private") {
      unknown(
        `the person reads ${session.project} as ${own}, not as a private project they can read`
      );
    }
    const other = await projectAccess(second.request, session.project);
    if (other !== "unreadable") {
      unknown(
        `the second viewer reads ${session.project} as ${other}: they are no viewer without access`
      );
    }
    const row = await requireSuspended(page.request, session);
    if (recordedTime(row.suspended_since) !== suspendedAt) {
      unknown(
        `${session.id} reads suspended since ${row.suspended_since ?? "(none)"}, not the recorded ` +
          `${session.suspended_since}: it suspended again after the recorded suspend`
      );
    }
    await openMachine(page, fixture.machine);
    await checkRow(page, session, true);
    await checkHiddenFrom(second, fixture.machine, session.id);
  } finally {
    await second.close();
  }
});

test("e-unreadable-projects: a suspended session whose record names no readable project shows to its own person alone @suspended", async ({
  browser,
  page,
}) => {
  const fixture = readFixture();
  const session =
    fixture.unreadable_projects ?? unknown("the fixture names no session with unreadable projects");
  const owner =
    typeof session.owner === "string" && session.owner !== ""
      ? session.owner.toLowerCase()
      : unknown(`the fixture names no person of ${session.id} (unreadable_projects.owner)`);
  const secondState =
    fixture.second_viewer_storage_state ??
    unknown("the fixture names no second viewer's sign-in state");
  const second = await viewer(browser, secondState);
  try {
    const first = await signedInAs(page.request);
    if (first !== owner) {
      unknown(
        `the person signed in is ${first ?? "no one"}, not ${owner}, the person the fixture ` +
          `records for ${session.id} (unreadable_projects.owner)`
      );
    }
    const other = await signedInAs(second.request);
    if (other === undefined || other === first) {
      unknown(
        `the second viewer is signed in as ${other ?? "no one"}: the case needs another person`
      );
    }
    await requireSuspended(page.request, session);
    await openMachine(page, fixture.machine);
    await checkRow(page, session, true);
    await checkHiddenFrom(second, fixture.machine, session.id);
  } finally {
    await second.close();
  }
});
