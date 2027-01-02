import { readFileSync } from "node:fs";
import { type BrowserContext, chromium, type Page, type Response } from "@playwright/test";

type Person = { email: string; login: string; password_file: string };
type Actor = { kind?: string; id?: string; proven?: boolean; act?: unknown };
type DispatchEvent = { id: number; seq: number; type: string; issue_key: string | null; actor: Actor; payload: unknown };
type SignIn = {
  step: "sign-in";
  typed: string;
  outcome: "signed-in" | "refused-by-issuer" | "refused-by-dispatch";
  issuer_message?: string;
  callback_status?: number;
  callback_answer?: string;
  reached_callback: boolean;
  session_cookie: boolean;
  whoami: string | null;
  at: string;
};

const usage = `usage:
  bun driver.ts sign-in [--login <name>] [--password-file <file>] [--hint <name>] [--issuer-route <issuer=relay>]
  bun driver.ts move <ISSUE> status <backlog|todo>
  bun driver.ts move <ISSUE> answer <ASK-ID> <text>
  bun driver.ts move <ISSUE> approve <ASK-ID>
environment: TEST_PERSON_DISPATCH_URL (Dispatch's origin), TEST_PERSON_FILE (enrol-person.sh's line)`;

function fail(message: string): never {
  console.error(`driver.ts: ${message}`);
  process.exit(2);
}

function required(name: string): string {
  const value = process.env[name];
  if (!value) fail(`${name} is unset\n${usage}`);
  return value;
}

const dispatch = new URL(required("TEST_PERSON_DISPATCH_URL")).origin;
const person: Person = JSON.parse(readFileSync(required("TEST_PERSON_FILE"), "utf8"));
const timeout = Number(process.env.TEST_PERSON_TIMEOUT_MS ?? 60_000);

function options(args: string[]): Map<string, string> {
  const found = new Map<string, string>();
  for (let index = 0; index < args.length; index += 2) {
    const name = args[index];
    const value = args[index + 1];
    if (!name?.startsWith("--") || value === undefined) fail(`unexpected argument ${name}\n${usage}`);
    found.set(name.slice(2), value);
  }
  return found;
}

async function sessionCookie(context: BrowserContext): Promise<boolean> {
  return (await context.cookies(dispatch)).some((cookie) => cookie.name === "dsession" && cookie.value !== "");
}

async function whoami(context: BrowserContext): Promise<string | null> {
  const answer = await context.request.get(`${dispatch}/auth/whoami`, { failOnStatusCode: false });
  if (!answer.ok()) return null;
  const body = await answer.json();
  return typeof body.login === "string" ? body.login : null;
}

async function signIn(page: Page, choice: Map<string, string>, next = "/"): Promise<SignIn> {
  const context = page.context();
  const typed = choice.get("login") ?? person.login;
  const password = readFileSync(choice.get("password-file") ?? person.password_file, "utf8");
  const hint = choice.get("hint");
  const start = new URL("/auth/start", dispatch);
  start.searchParams.set("next", next);
  if (hint) {
    for (const name of ["login_hint", "user", "email", "login"]) start.searchParams.set(name, hint);
    await page.route(
      (url) => url.pathname.endsWith("/protocol/openid-connect/auth"),
      (route) => {
        const url = new URL(route.request().url());
        url.searchParams.set("login_hint", hint);
        return route.continue({ url: url.toString() });
      }
    );
  }
  let reachedCallback = false;
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (url.origin === dispatch && url.pathname === "/auth/callback") reachedCallback = true;
  });
  await page.goto(start.toString());
  await page.locator("#username").fill(typed);
  await page.locator("#password").fill(password);
  const callback = page
    .waitForResponse(
      (response) => {
        const url = new URL(response.url());
        return url.origin === dispatch && url.pathname === "/auth/callback";
      },
      { timeout }
    )
    .then((response): { kind: "callback"; response: Response } => ({ kind: "callback", response }));
  const refused = page
    .getByText(/invalid username or password/i)
    .first()
    .waitFor({ timeout })
    .then(async (): Promise<{ kind: "issuer"; text: string }> => ({
      kind: "issuer",
      text: (await page.getByText(/invalid username or password/i).first().textContent())?.trim() ?? "",
    }));
  callback.catch(() => undefined);
  refused.catch(() => undefined);
  await page.locator("#kc-login").click();
  const first = await Promise.race([callback, refused]);
  const at = new Date().toISOString();
  if (first.kind === "issuer") {
    return {
      step: "sign-in",
      typed,
      outcome: "refused-by-issuer",
      issuer_message: first.text,
      reached_callback: reachedCallback,
      session_cookie: await sessionCookie(context),
      whoami: await whoami(context),
      at,
    };
  }
  const status = first.response.status();
  let answer: string | undefined;
  if (status !== 302) {
    answer = (await first.response.text()).replace(/\s+/g, " ").slice(0, 400);
  } else {
    await page.waitForURL((url) => url.origin === dispatch && url.pathname !== "/auth/callback", { timeout });
  }
  const signedIn = await sessionCookie(context);
  return {
    step: "sign-in",
    typed,
    outcome: status === 302 && signedIn ? "signed-in" : "refused-by-dispatch",
    callback_status: status,
    callback_answer: answer,
    reached_callback: reachedCallback,
    session_cookie: signedIn,
    whoami: await whoami(context),
    at,
  };
}

async function issueEvents(context: BrowserContext, key: string, query: string): Promise<DispatchEvent[]> {
  const answer = await context.request.get(`${dispatch}/api/v2/issues/${encodeURIComponent(key)}/events?${query}`);
  if (!answer.ok()) throw new Error(`GET events of ${key} answered ${answer.status()}: ${await answer.text()}`);
  return (await answer.json()).items as DispatchEvent[];
}

async function lastSeq(context: BrowserContext, key: string): Promise<number> {
  const [last] = await issueEvents(context, key, "before=2147483647&limit=1");
  return last?.seq ?? 0;
}

async function issueStatus(context: BrowserContext, key: string): Promise<string> {
  const answer = await context.request.get(`${dispatch}/api/v1/issues/${encodeURIComponent(key)}`);
  if (!answer.ok()) throw new Error(`GET ${key} answered ${answer.status()}: ${await answer.text()}`);
  return (await answer.json()).status;
}

const statusNames: Record<string, string> = { backlog: "Backlog", todo: "Todo" };

async function moveStatus(page: Page, key: string, status: string): Promise<Response> {
  const name = statusNames[status] ?? fail(`status must be backlog or todo, not ${status}`);
  await page.goto(`${dispatch}/issues/${encodeURIComponent(key)}`);
  const header = page.getByRole("main");
  const label = /^Status( |$)/;
  const control = header.getByRole("button", { name: label }).or(header.getByRole("combobox", { name: label }));
  await control.click({ timeout });
  const written = page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname.endsWith(`/issues/${key}`) &&
      "status" in (response.request().postDataJSON() ?? {}),
    { timeout }
  );
  await page.getByRole("option", { exact: true, name }).click({ timeout });
  return written;
}

async function move(page: Page, args: string[]): Promise<void> {
  const [key, verb, ...rest] = args;
  if (!key || !verb) fail(usage);
  const signedIn = await signIn(page, new Map(), `/issues/${encodeURIComponent(key)}`);
  if (signedIn.outcome !== "signed-in") {
    console.log(JSON.stringify(signedIn));
    fail(`sign-in as ${person.login} did not pass`);
  }
  const context = page.context();
  const whoamiAnswer = await context.request.get(`${dispatch}/auth/whoami`);
  const headBefore = Number((await whoamiAnswer.json()).event_head);
  const before = await lastSeq(context, key);
  let transition: string;
  let response: Response;
  if (verb === "status") {
    const to = rest[0] ?? fail(usage);
    const from = await issueStatus(context, key);
    transition = `status ${from} -> ${to}`;
    response = await moveStatus(page, key, to);
  } else {
    fail(`${verb} is not yet a move this driver makes\n${usage}`);
  }
  const answeredAt = new Date().toISOString();
  if (response.status() !== 200) {
    fail(`the move answered ${response.status()}: ${(await response.text()).slice(0, 400)}`);
  }
  const deadline = Date.now() + timeout;
  let mine: DispatchEvent | undefined;
  while (!mine && Date.now() < deadline) {
    const after = await issueEvents(context, key, `after=${before}&limit=50`);
    mine = after.find((event) => event.type === "issue.updated" && event.actor?.id === person.email);
    if (!mine) await page.waitForTimeout(250);
  }
  console.log(
    JSON.stringify({
      step: "move",
      issue: key,
      transition,
      head_before: headBefore,
      seq_before: before,
      event: mine ? { id: mine.id, seq: mine.seq, type: mine.type } : null,
      actor: mine?.actor ?? null,
      answered_status: response.status(),
      answered_at: answeredAt,
    })
  );
  if (!mine) fail(`no issue.updated event of ${person.email} on ${key} after seq ${before}`);
}

const [command, ...rest] = process.argv.slice(2);
const browser = await chromium.launch({ executablePath: process.env.TEST_PERSON_CHROMIUM || undefined });
const page = await (await browser.newContext()).newPage();
try {
  switch (command) {
    case "sign-in": {
      const choice = options(rest);
      const hint = choice.get("hint");
      if (hint) await page.context().setExtraHTTPHeaders({ "X-Dispatch-User": hint });
      console.log(JSON.stringify(await signIn(page, choice)));
      break;
    }
    case "move":
      await move(page, rest);
      break;
    default:
      fail(usage);
  }
} catch (error) {
  const evidence = process.env.TEST_PERSON_EVIDENCE;
  if (evidence) {
    const stamp = `${command}-${Date.now()}`;
    await page.screenshot({ fullPage: true, path: `${evidence}/${stamp}.png` }).catch(() => undefined);
    const snapshot = await page.locator("body").ariaSnapshot().catch(() => "");
    await Bun.write(`${evidence}/${stamp}.txt`, `${page.url()}\n${snapshot}\n`);
    console.error(`driver.ts: the page at the failure: ${evidence}/${stamp}.png and .txt`);
  }
  throw error;
} finally {
  await browser.close();
}
