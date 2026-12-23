/** The browser proof of force-start-driver.ts: in one signed-in browser context it opens a
 *  project's Board or List, or an issue page, reads the person's permission as the page reads it,
 *  captures the scoped Force start control on desktop and phone, and presses it where the order
 *  says. The driver owns every credential, the one browser and every evidence file, and lends this
 *  module what it needs of them (`Driver`). */
import { join } from "node:path";
import {
  type Browser,
  type ElementHandle,
  expect,
  type Locator,
  type Page,
  type Response,
} from "@playwright/test";
import { z } from "zod";
import { expectTimeout } from "./expect-timeout";
import { issueDetailsButton, openIssueDetails } from "./issue-details";
import { withIssuePage } from "./issue-page-option";

export const ProjectSurfaceSchema = z.object({
  key: z.string(),
  view: z.enum(["Board", "List"]),
  filter: z.string(),
  neighbor: z.string(),
});
export const BrowserOrderSchema = z.object({
  op: z.literal("browser"),
  as: z.string(),
  issue: z.string(),
  visible: z.boolean(),
  newPage: z.boolean(),
  project: ProjectSurfaceSchema.optional(),
  conversation: z.boolean().optional(),
  permission: z.enum(["absent-field", "failed-read"]).optional(),
  click: z.boolean().optional(),
  state: z.string().optional(),
  code: z.string().optional(),
});
export type BrowserOrder = z.output<typeof BrowserOrderSchema>;
type ProjectOrder = z.output<typeof ProjectSurfaceSchema>;

export class MissingProjectForceStart extends Error {}

/** What the browser proof takes from the driver. */
export interface Driver {
  url: string;
  out: string;
  /** The one browser every order's context opens in. */
  browser(): Promise<Browser>;
  /** The dev sign-in an order's `as` names. */
  person(name: string): { owner: string; cookie: string };
  /** The next evidence file's number. */
  serial(): number;
  /** Names the step a failure of the running order reports. */
  stage(failure: string): void;
  evidence(name: string, value: unknown): Promise<void>;
  publicValue(value: unknown): unknown;
  redact(text: string): string;
  describe(error: unknown): string;
}

/** A held order's turn with the rig: `ready` says the page reached the step the rig acts at, and
 *  `wait` settles once the rig has acted. */
export interface Refresh {
  ready: () => void;
  wait: Promise<void>;
}

/** `expect` for what the page shows, at the browser suite's wait for the server and the page
 *  (`expectTimeout`): no test runner sets one here, and Playwright's own default is 5 s. */
const expectPage = expect.configure({ timeout: expectTimeout });
const object = (value: unknown) => z.record(z.string(), z.unknown()).parse(value);
const DESKTOP = { width: 1440, height: 1000 };
const PHONE = { width: 390, height: 844 };

/** One order on its page: `name` is the project view or the issue page's layout, and each evidence
 *  file and picture the order writes is named from `prefix`. */
interface Proof {
  driver: Driver;
  order: BrowserOrder;
  page: Page;
  name: string;
  prefix: string;
  /** The path of the order's real Force start POST. */
  postPath: string;
}

/** A full-page picture of the proof's page, named by `suffix`. */
function shot({ driver, page, prefix }: Proof, suffix: string) {
  return page.screenshot({ path: join(driver.out, `${prefix}${suffix}.png`), fullPage: true });
}

/** Where an order opens and its checks around the Force start control, chosen once. */
interface SurfaceChecks {
  address: string;
  control: Locator;
  /** Brings a loaded page to where the control shows. */
  open(): Promise<void>;
  /** A capture's desktop checks, the control's own among them, before its picture. */
  desktop(suffix: string, visible: boolean): Promise<void>;
  /** A capture's phone checks, before the control's own. */
  phone(): Promise<void>;
  /** What still shows once a failed permission refresh hid the control. */
  drawn(): Promise<void>;
  /** Readies the control for the press whose POST is awaited. */
  beforePress(): Promise<void>;
  press(): Promise<void>;
}
interface IssueSurface extends SurfaceChecks {
  kind: "issue";
}
interface ProjectSurface extends SurfaceChecks {
  kind: "project";
  /** Each Force start POST the context sent. */
  posts: string[];
  /** Holds that the press left the page on this project view, with the row selection kept. */
  stayed(): Promise<void>;
  /** Whether the card or row the press began in has left the page. */
  hostDetached(): Promise<boolean>;
}
type Surface = IssueSurface | ProjectSurface;

/** Holds `control` shown, or absent from the page. */
async function shown(control: Locator, visible: boolean) {
  if (visible) await expectPage(control).toBeVisible();
  else await expectPage(control).toHaveCount(0);
}

/** The issue page: today's with its Details open, or the new one with its margin shown. */
function issueSurface({ order, page }: Proof): IssueSurface {
  const control = page.getByRole("button", { name: `Force start ${order.issue}`, exact: true });
  const shared = {
    kind: "issue" as const,
    address: `/issues/${order.issue}${order.conversation ? "/conversation" : ""}`,
    control,
    desktop: (_suffix: string, visible: boolean) => shown(control, visible),
    beforePress: async () => {},
    press: () => control.click(),
  };
  if (order.newPage)
    return {
      ...shared,
      async open() {
        await expectPage(page.getByTestId("issue-column")).toBeVisible();
        await expectPage(page.locator("[data-issue-page]")).toHaveCount(1);
        await page.keyboard.press("Shift+M");
        await expectPage(page.getByTestId("desktop-margin-shell")).toBeVisible();
      },
      phone: () =>
        expectPage(page.getByRole("dialog", { name: "Details", exact: true })).toBeVisible(),
      drawn: () => expectPage(page.getByTestId("issue-column")).toBeVisible(),
    };
  return {
    ...shared,
    async open() {
      // The helper waits Playwright's default, so the header is awaited here first.
      await expectPage(issueDetailsButton(page)).toBeVisible();
      await openIssueDetails(page);
      await expectPage(page.locator("[data-issue-page]")).toHaveCount(0);
    },
    phone: async () => {},
    drawn: () => expectPage(issueDetailsButton(page)).toBeVisible(),
  };
}

/** A project's Board or List, filtered to the target and an ordinary P0 neighbour, with the
 *  target's Force start control scoped to its own card or row. */
function projectSurface(proof: Proof, project: ProjectOrder): ProjectSurface {
  const { driver, order, page, name, prefix } = proof;
  const projectPath = `/projects/${project.key}/issues`;
  const issues =
    project.view === "Board"
      ? page.getByRole("region", { name: "Project board", exact: true })
      : page.getByRole("table", { name: "Project issues table", exact: true });
  const host = (key: string) =>
    issues.locator(
      project.view === "Board" ? `[data-board-card="${key}"]` : `tr[data-issue-row="${key}"]`
    );
  const priority = (key: string) =>
    host(key).getByRole("button", { name: `Priority of ${key} P0`, exact: true });
  const actionName = `Force start ${order.issue}`;
  const control = host(order.issue).getByRole("button", { name: actionName, exact: true });
  const toggle = page.getByRole("button", { name: project.view, exact: true });
  const selection =
    project.view === "List"
      ? host(project.neighbor).getByRole("checkbox", {
          name: `Select ${project.neighbor}`,
          exact: true,
        })
      : undefined;
  const posts: string[] = [];
  page.context().on("request", (req) => {
    const path = new URL(req.url()).pathname;
    if (req.method() === "POST" && path.endsWith("/force-start-requests")) posts.push(path);
  });
  let originalHost: ElementHandle<HTMLElement | SVGElement> | undefined;
  const checkProjectRows = async () => {
    await expectPage(host(order.issue), `${name} target ${order.issue}`).toHaveCount(1);
    await expectPage(priority(order.issue), `${name} target has numeric P0`).toBeVisible();
    await expectPage(priority(project.neighbor), `${name} unrelated row has P0`).toBeVisible();
  };
  return {
    kind: "project",
    address: `${projectPath}?q=${encodeURIComponent(project.filter)}`,
    control,
    posts,
    async open() {
      driver.stage(`${name} preflight: view selection`);
      await toggle.click();
      await expectPage(toggle).toHaveAttribute("aria-pressed", "true");
      await expectPage(page).toHaveURL((url) => url.pathname === projectPath);
      await expectPage(issues).toBeVisible();
    },
    async desktop(suffix, visible) {
      driver.stage(`${name} preflight: project and both numeric P0 controls`);
      await checkProjectRows();
      await priority(order.issue).scrollIntoViewIfNeeded();
      if (visible && suffix === "") {
        await driver.evidence(`${prefix}-preflight.json`, {
          path: projectPath,
          view: project.view,
          target: order.issue,
          ordinary: project.neighbor,
          priority: 0,
        });
        await shot(proof, "-preflight-desktop");
      }
      const failure = `${name}: scoped ${actionName} visibility`;
      driver.stage(failure);
      if (visible) {
        try {
          await expectPage(control, failure).toBeVisible();
        } catch (cause) {
          await checkProjectRows();
          await expectPage(control).toHaveCount(0);
          throw new MissingProjectForceStart(failure, { cause });
        }
        await expectPage(page.getByRole("button", { name: actionName, exact: true })).toHaveCount(
          1
        );
      } else {
        await expectPage(page.getByRole("button", { name: actionName, exact: true })).toHaveCount(
          0
        );
      }
    },
    phone: checkProjectRows,
    drawn: checkProjectRows,
    async beforePress() {
      await page.setViewportSize(DESKTOP);
      await selection?.check();
      if (selection) await expectPage(selection).toBeChecked();
      await control.focus();
      // Capture the host before pressing so this proof can detect replacement of that exact node.
      originalHost = await host(order.issue).elementHandle();
    },
    press: () => control.press("Enter"),
    async stayed() {
      expect(new URL(page.url()).pathname, "action stayed on the same project surface").toBe(
        projectPath
      );
      await expectPage(toggle).toHaveAttribute("aria-pressed", "true");
      if (selection) await expectPage(selection).toBeChecked();
    },
    async hostDetached() {
      return originalHost !== undefined && !(await originalHost.evaluate((el) => el.isConnected));
    },
  };
}

/** Holds the surface's control `visible` or absent on desktop and then on phone, with a picture of
 *  each named by `suffix`. */
async function capture(proof: Proof, surface: Surface, suffix: string, visible: boolean) {
  const { page } = proof;
  await page.setViewportSize(DESKTOP);
  await surface.desktop(suffix, visible);
  await shot(proof, `${suffix}-desktop`);
  await page.setViewportSize(PHONE);
  await surface.phone();
  await shown(surface.control, visible);
  await shot(proof, `${suffix}-phone`);
}

/** A held press on a project surface: the real POST answers pending and the page says so, with the
 *  control still focused and the view kept; once the rig releases publication, Check result reads
 *  the saved request and the page says Started. A page that shows either wrongly is answered as
 *  the order's `stderr`, with its evidence and picture, not as a failed order. */
async function pendingThenStarted(
  proof: Proof,
  surface: ProjectSurface,
  refresh: Refresh,
  status: number,
  result: Record<string, unknown>
): Promise<string | undefined> {
  const { driver, order, page, name, prefix, postPath } = proof;
  const id = z.string().parse(result.request_id);
  expect(result, "real project-surface POST").toMatchObject({
    issue: order.issue,
    state: "pending",
  });
  await driver.evidence(`${prefix}-pending.json`, { status, body: driver.publicValue(result) });
  const displayed = page.getByRole("status").filter({ hasText: id });
  let uiError: string | undefined;
  const recordUIError = async (stage: string, cause: unknown) => {
    const hostDetached = await surface.hostDetached();
    uiError = driver.redact(
      `${name} ${stage}; hostDetached=${hostDetached}\n${driver.describe(cause)}`
    );
    await driver.evidence(`${prefix}-ui-error.json`, { stage, hostDetached, error: uiError });
    await shot(proof, "-ui-error");
  };
  try {
    await expectPage(displayed).toContainText("Pending. No outcome is known.");
    await expectPage(displayed).toBeVisible();
    await expectPage(surface.control).toBeFocused();
    await surface.stayed();
    await shot(proof, "-pending");
  } catch (cause) {
    await recordUIError("pending confirmation", cause);
  }
  // The test holds only publication, not admission; release it after the actual pending
  // answer so the same page can recover the stored decision, even when the row moved.
  refresh.ready();
  await refresh.wait;
  if (!uiError) {
    try {
      const check = page.getByRole("button", { name: "Check result", exact: true });
      await expectPage(check).toBeVisible();
      const recovery = page
        .waitForResponse(
          (response) =>
            response.request().method() === "GET" &&
            new URL(response.url()).pathname === `${postPath}/${id}`,
          { timeout: 60_000 }
        )
        .catch(() => null);
      await check.click();
      const recovered = await recovery;
      if (recovered === null) throw new Error("Check result did not read the saved request");
      expect(recovered.status()).toBe(200);
      const body = driver.publicValue(await recovered.json());
      await driver.evidence(`${prefix}-recovered.json`, body);
      expect(body).toMatchObject({
        result: { request_id: id, issue: order.issue, state: "started" },
      });
      await expectPage(displayed).toContainText("Started.");
      await expectPage(displayed).toBeVisible();
      await surface.stayed();
    } catch (cause) {
      await recordUIError("terminal confirmation", cause);
    }
  }
  return uiError;
}

/** Presses the surface's control, reads the real POST's answer and holds what the page shows of
 *  it, then takes the result's pictures on the screen the press ended on and on desktop. */
async function pressForceStart(proof: Proof, surface: Surface, refresh: Refresh | undefined) {
  const { driver, order, page, postPath } = proof;
  await surface.beforePress();
  const answer = page
    .waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === postPath,
      { timeout: 90_000 }
    )
    .catch(() => null);
  await surface.press();
  const response = await answer;
  if (response === null) throw new Error("Force start POST did not answer within 90s");
  const status = response.status();
  const result = object(await response.json());
  let uiError: string | undefined;
  if (surface.kind === "project" && refresh && order.state === "pending") {
    uiError = await pendingThenStarted(proof, surface, refresh, status, result);
  } else if (order.state) {
    driver.stage("browser displayed daemon result");
    expect(result.state, "browser real daemon result").toBe(order.state);
    const displayed = page
      .getByRole("status")
      .filter({ hasText: z.string().parse(result.request_id) });
    await expectPage(displayed).toContainText(
      order.state === "started" ? "Started." : z.string().parse(result.code)
    );
  }
  if (order.code) {
    const failure = "browser named prerequisite refusal";
    driver.stage(failure);
    expect(result.code, failure).toBe(order.code);
    if (!order.state)
      await expectPage(
        page
          .getByRole("alert")
          .filter({ hasText: z.string().parse(result.error ?? result.message) })
      ).toBeVisible();
  }
  await shot(proof, "-result-phone");
  await page.setViewportSize(DESKTOP);
  await shot(proof, "-result-desktop");
  return { status, result, uiError };
}

/** Answers one browser order in a context of its own: the page's permission reads, the surface's
 *  captures, a held order's turn with the rig, a failed permission refresh and the press. Its HTTP
 *  trace is written whether the order passes or fails. */
export async function browserCase(driver: Driver, order: BrowserOrder, refresh?: Refresh) {
  const c = driver.person(order.as);
  const browser = await driver.browser();
  const context = await browser.newContext({
    baseURL: driver.url,
    viewport: DESKTOP,
    serviceWorkers: "block",
  });
  const value = c.cookie.slice(c.cookie.indexOf("=") + 1);
  await context.addCookies([
    { name: "dsession", value, url: driver.url, httpOnly: true, sameSite: "Lax" },
  ]);
  if (order.newPage) await withIssuePage(context, c.owner);
  const trace: unknown[] = [];
  let failPermissionReads = false;
  let failedPermissionReads = 0;
  await context.route("**/auth/whoami", async (route) => {
    if (failPermissionReads) {
      await route.abort("failed");
    } else if (order.permission === "absent-field") {
      const response = await route.fetch();
      if (response.status() !== 200) {
        await route.fulfill({ response });
        return;
      }
      const body = object(await response.json());
      expect(body.force_start, "older-server case begins with a real granted answer").toBe(true);
      // Model an older server's answer shape: remove only force_start and change nothing else.
      delete body.force_start;
      await route.fulfill({ response, json: body });
    } else await route.continue();
  });
  context.on("requestfailed", (req) => {
    const path = new URL(req.url()).pathname;
    if (path === "/auth/whoami") {
      failedPermissionReads++;
      trace.push({ method: req.method(), path, failure: req.failure()?.errorText });
    }
  });
  context.on("response", (response) => {
    const req = response.request();
    const path = new URL(req.url()).pathname;
    if (path.startsWith("/api/") || path === "/auth/whoami")
      trace.push({ method: req.method(), path, status: response.status() });
  });
  const page = await context.newPage();
  const name = order.project?.view ?? (order.newPage ? "outline" : "classic");
  const proof: Proof = {
    driver,
    order,
    page,
    name,
    prefix: `${driver.serial()}-page-${order.as}-${order.issue}-${name}${order.conversation ? "-conversation" : ""}`,
    postPath: `/api/v2/issues/${order.issue}/force-start-requests`,
  };
  const surface = order.project ? projectSurface(proof, order.project) : issueSurface(proof);
  try {
    const readPermission = async (response: Response, visible: boolean) => {
      const body = object(await response.json());
      expect(body.login, "actual browser identity answered").toBe(c.owner);
      if (order.permission === "absent-field")
        expect(body, "older-server answer omits only the permission field").not.toHaveProperty(
          "force_start"
        );
      else expect(body.force_start, "actual browser permission answer").toBe(visible);
      trace.push({ path: "/auth/whoami", login: body.login, force_start: body.force_start });
      await response.finished();
    };
    if (order.permission === "failed-read") await page.clock.install();
    const initial = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === "/auth/whoami" &&
        response.status() === 200,
      { timeout: 60_000 }
    );
    await page.goto(surface.address);
    await readPermission(await initial, order.visible);
    await surface.open();
    driver.stage("browser scoped control visibility");
    await capture(proof, surface, "", order.visible);
    if (refresh !== undefined && !order.click) {
      // The rig deletes this signed-in person's stored grant between these two orders.
      refresh.ready();
      await refresh.wait;
      await page.setViewportSize(DESKTOP);
      driver.stage("browser revoked grant refresh");
      const refreshed = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" &&
          new URL(response.url()).pathname === "/auth/whoami" &&
          response.status() === 200,
        { timeout: 60_000 }
      );
      await page.reload();
      await readPermission(await refreshed, false);
      await surface.open();
      await capture(proof, surface, "-revoked", false);
    }
    if (order.permission === "failed-read") {
      expect(order.visible, "failed refresh begins with granted browser authority").toBe(true);
      failPermissionReads = true;
      // Use the app's stale-query focus refetch, without reloading or replacing cached data.
      await page.evaluate(() => {
        Object.defineProperty(document, "visibilityState", {
          configurable: true,
          value: "hidden",
        });
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
      });
      await page.clock.fastForward(31_000);
      await page.evaluate(() => {
        Object.defineProperty(document, "visibilityState", {
          configurable: true,
          value: "visible",
        });
        document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
      });
      await expectPage.poll(() => failedPermissionReads).toBeGreaterThan(0);
      driver.stage("browser hides cached authority after failed permission refresh");
      await capture(proof, surface, "-failed-read", false);
      await surface.drawn();
    }
    let result: Record<string, unknown> = {},
      status: number | undefined,
      uiError: string | undefined;
    if (order.click) ({ status, result, uiError } = await pressForceStart(proof, surface, refresh));
    if (surface.kind === "project")
      expect(
        surface.posts,
        `${name} must issue only the scoped POST, and only when clicked`
      ).toEqual(order.click ? [proof.postPath] : []);
    if (order.click)
      await driver.evidence(`${proof.prefix}-result.json`, {
        status,
        body: driver.publicValue(result),
      });
    await driver.evidence(`${proof.prefix}-http.json`, trace);
    return { status, body: result, stderr: uiError };
  } finally {
    await driver.evidence(`${proof.prefix}-http.json`, trace);
    await context.close();
  }
}
