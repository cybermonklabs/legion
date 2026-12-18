/** @stack real an agent's headless browser on the page with its person's own agent token as its
 *  bearer and no cookie (e2e/tools/bearer-browser.ts): the server resolves the bearer on the
 *  identity read, the document socket and the live socket as the API does, refuses a read-only
 *  bearer's live socket and edits, signs in nobody for a bearer without the person scope, and
 *  closes a revoked bearer's document socket at its next heartbeat; the context reaches no host
 *  but the server */
import { createServer, type IncomingMessage, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { setTimeout as sleep } from "node:timers/promises";

import type { Request, Response, WebSocket } from "@playwright/test";

import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  userHeaders,
} from "./api";
import { connectedDot, documentEditor, typeAtEnd } from "./editor";
import { answerOf, rowName, rowsStay, type StoredEditRow, storedRows } from "./kept-edits";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";
import { openBearerContext } from "./tools/bearer-browser";

// The page's own test hook this file sets on its window.
declare global {
  interface Window {
    /** While true, the document socket sends nothing, so a typed edit is a saved row alone
     *  (`packages/proof-editor/src/transport.ts`). */
    __dispatchHoldSocketSends?: boolean;
  }
}

/** What the document holds before the agent's page types into it. */
const SHOWS = "Written before the agent opened it.";

/** How long a read-only page's typing is watched for a stored edit or a saved row: longer than a
 *  keystroke's trip to the server and a room's write, so a typed edit would have landed by its
 *  end. */
const WATCH_MS = 3000;

/** A personal agent token of alice's, as `POST /api/v1/me/agent-tokens` answers it. */
interface MintedToken {
  readonly id: string;
  readonly token: string;
}

/** Mints alice a personal agent token named `name` holding `scopes`, through her cookie at the
 *  route Settings mints one on. */
async function mint(name: string, scopes: readonly string[]): Promise<MintedToken> {
  const response = await fetch(new URL("/api/v1/me/agent-tokens", baseUrl), {
    body: JSON.stringify({ name, scopes }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the mint of ${name}: ${await response.clone().text()}`).toBe(201);
  return (await response.json()) as MintedToken;
}

/** Revokes `token` through alice's cookie, as Settings' Revoke does. */
async function revoke(token: MintedToken): Promise<void> {
  const response = await fetch(new URL(`/api/v1/me/agent-tokens/${token.id}`, baseUrl), {
    headers: await userHeaders("alice"),
    method: "DELETE",
  });
  expect(response.ok, `the revoke of the bearer: ${response.status} ${await response.text()}`).toBe(
    true
  );
}

/** A document of an issue in alice's project, holding `SHOWS`. */
async function agentDocument(): Promise<{ readonly id: string; readonly path: string }> {
  await createProject({ key: "AGENT", name: "Agent pages" });
  const issue = await createIssue({ project: "AGENT", title: "The agent's page" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `# Notes\n\n${SHOWS}\n`,
    name: "Notes",
  });
  return { id: artifact.id, path: `/issues/${issue.key}/artifacts/${artifact.slug}` };
}

/** Opens a context of the agent's browser with `token` as its bearer, for `origin` (the server's
 *  by default), runs `use` on a page of it, and closes the context. */
async function withAgentPage(
  browser: Browser,
  token: MintedToken,
  use: (page: Page, context: BrowserContext) => Promise<void>,
  origin = baseUrl
): Promise<void> {
  const context = await openBearerContext(browser, { bearer: token.token, origin });
  try {
    await use(await context.newPage(), context);
  } finally {
    await context.close();
  }
}

/** The line of the navigation that names who is signed in. */
function signedInAs(page: Page) {
  return page.getByText(/^Signed in as \S+$/u);
}

/** What `page` sent the server under `bearer` from the call on: how many requests, each request
 *  that did not carry the bearer, and each answer that refused the credential (a 401, or a 409
 *  `LOGIN_CHANGED` to a page write), as its method, path and code. */
function bearerRecord(
  page: Page,
  bearer: string
): () => Promise<{ sent: number; unbearing: string[]; refused: string[] }> {
  const server = new URL(baseUrl).origin;
  const sent: Request[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).origin === server) sent.push(request);
  });
  const answered: Response[] = [];
  page.on("response", (response) => {
    if (response.status() === 401 || response.status() === 409) answered.push(response);
  });
  const line = (request: Request, what: string) =>
    `${request.method()} ${new URL(request.url()).pathname} ${what}`;
  return async () => {
    const unbearing: string[] = [];
    for (const request of sent) {
      if ((await request.headerValue("authorization")) !== `Bearer ${bearer}`) {
        unbearing.push(line(request, "without the bearer"));
      }
    }
    const refused: string[] = [];
    for (const response of answered) {
      const { code } = await answerOf(response);
      if (response.status() === 401 || code === "409 LOGIN_CHANGED") {
        refused.push(line(response.request(), code));
      }
    }
    return { refused, sent: sent.length, unbearing };
  };
}

/** What each `/ws/live` socket `page` opens comes to: `refused <status>` for an upgrade the server
 *  answered with that status, `served` once the socket receives a frame, and `open` until either.
 *  Chromium reports a refused upgrade's status only in the socket's error. */
function liveSocketOutcomes(page: Page): () => readonly string[] {
  const outcomes: string[] = [];
  page.on("websocket", (socket) => {
    if (new URL(socket.url()).pathname !== "/ws/live") return;
    const at = outcomes.push("open") - 1;
    socket.on("socketerror", (error) => {
      const status = /Unexpected response code: (\d+)/u.exec(error)?.[1];
      outcomes[at] = status === undefined ? `failed: ${error}` : `refused ${status}`;
    });
    socket.on("framereceived", () => {
      outcomes[at] = "served";
    });
  });
  return () => outcomes;
}

/** `server` listening on a port of its own on this machine, so at an origin of its own. */
async function listening(
  server: Server
): Promise<{ readonly origin: string; readonly close: () => Promise<void> }> {
  const up = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", up.resolve);
  await up.promise;
  const { port } = server.address() as AddressInfo;
  return {
    close: () => {
      const closed = Promise.withResolvers<void>();
      server.close((error) => (error === undefined ? closed.resolve() : closed.reject(error)));
      return closed.promise;
    },
    origin: `http://127.0.0.1:${port}`,
  };
}

/** A second server on this machine, at an origin that is not Dispatch's, that records each request
 *  and socket upgrade it receives as its method and path, and whether it carried an
 *  `Authorization` header. */
async function otherHost(): Promise<{
  readonly origin: string;
  readonly received: () => readonly string[];
  readonly close: () => Promise<void>;
}> {
  const received: string[] = [];
  const record = (request: IncomingMessage, what = "") => {
    const authorization = request.headers.authorization === undefined ? "" : " with a bearer";
    received.push(`${request.method} ${request.url}${what}${authorization}`);
  };
  const server = createServer((request, response) => {
    record(request);
    response.end("the other host");
  });
  server.on("upgrade", (request, socket) => {
    record(request, " (socket upgrade)");
    socket.destroy();
  });
  return { ...(await listening(server)), received: () => received };
}

/** A server that plays the agent's origin for a redirect, which Dispatch's test stack sends to no
 *  other origin (in production its sign-in link, `/auth/start`, sends the page to Google):
 *  `/redirect-<name>` answers 302 to `<target>/landed-<name>`, and any other path a page whose
 *  link `Through the redirect` goes to `/redirect-link`. */
async function redirectingOrigin(
  target: string
): Promise<{ readonly origin: string; readonly close: () => Promise<void> }> {
  const server = createServer((request, response) => {
    const path = new URL(request.url ?? "/", "http://origin.invalid").pathname;
    if (path.startsWith("/redirect-")) {
      response.writeHead(302, { Location: `${target}/landed-${path.slice("/redirect-".length)}` });
      response.end();
      return;
    }
    response.writeHead(200, { "Content-Type": "text/html" });
    response.end(
      '<!doctype html><title>origin</title><a href="/redirect-link">Through the redirect</a>'
    );
  });
  return listening(server);
}

// SLOW(>=2s): a page load of the document, its typing, and the stored text read until it holds
// what was typed.
test("an agent's page under its person's bearer loads as that person, sends the bearer on every request, holds no cookie, and stores what it types", async ({
  browser,
}) => {
  const document = await agentDocument();
  const token = await mint("The agent's page", ["person"]);
  await withAgentPage(browser, token, async (page, context) => {
    const record = bearerRecord(page, token.token);
    await page.goto(document.path);
    await expect(signedInAs(page)).toHaveText("Signed in as alice");
    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");

    const typed = "Typed by the agent through its bearer.";
    await typeAtEnd(page, typed);
    await expect
      .poll(async () => (await getArtifactText(document.id)).markdown, {
        message: "the stored text holds what the agent's page typed",
      })
      .toContain(typed);

    expect(await context.cookies(), "the agent's context holds no cookie").toEqual([]);
    const { refused, sent, unbearing } = await record();
    expect(sent, "the page sent the server its requests").toBeGreaterThan(0);
    expect(unbearing, "every request the page sent the server carried its bearer").toEqual([]);
    expect(refused, "no answer refused the bearer").toEqual([]);
  });
});

// SLOW(>=2s): the read-only page's typing is watched for WATCH_MS for a stored edit or a saved row.
test("an agent's page under a read-only bearer draws the document read-only while its live socket is refused, and stores nothing it types", async ({
  browser,
}) => {
  const document = await agentDocument();
  const token = await mint("The agent's reading page", ["person", "read"]);
  await withAgentPage(browser, token, async (page) => {
    const liveOutcomes = liveSocketOutcomes(page);
    await page.goto(document.path);
    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "false");
    await expect
      .poll(() => [...new Set(liveOutcomes())], {
        message: "every live socket the page opened was refused 403, and it opened one",
      })
      .toEqual(["refused 403"]);

    const before = (await getArtifactText(document.id)).markdown;
    const typed = "Typed through a read-only bearer.";
    await documentEditor(page).getByText(SHOWS).click();
    await page.keyboard.press("End");
    await page.keyboard.type(typed);
    await expect(documentEditor(page)).not.toContainText(typed);
    for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
      expect((await getArtifactText(document.id)).markdown, "nothing typed is stored").toBe(before);
      expect(await storedRows(page, document.id), "the page saved no row of its typing").toEqual(
        []
      );
      // A stored edit shows nowhere on a read-only page, so the stored text and the page's store
      // are read again and again for WATCH_MS; a quarter second between reads keeps the load light.
      await sleep(250);
    }
  });
});

test("an agent's page under a bearer without the person scope shows that nobody is signed in", async ({
  browser,
}) => {
  const document = await agentDocument();
  const token = await mint("A token that sets P0 alone", ["p0"]);
  await withAgentPage(browser, token, async (page) => {
    await page.goto(document.path);
    await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    await expect(signedInAs(page)).toHaveCount(0);
    await expect(documentEditor(page)).toHaveCount(0);
  });
});

// SLOW(>=2s): the server ends a revoked bearer's document socket at the socket's next heartbeat,
// which it takes every fifteen seconds, and its live socket at that socket's own.
test("a revoked bearer's document socket closes, and the text its page had not sent stays a saved row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await agentDocument();
  const token = await mint("The agent's page", ["person"]);
  await withAgentPage(browser, token, async (page) => {
    // Each document socket, with when it last received a frame and when it closed.
    const documentSockets: { socket: WebSocket; heard?: number; closed?: number }[] = [];
    page.on("websocket", (socket) => {
      if (new URL(socket.url()).pathname !== `/ws/doc/${document.id}`) return;
      const seen: (typeof documentSockets)[number] = { socket };
      documentSockets.push(seen);
      socket.on("framereceived", () => {
        seen.heard = Date.now();
      });
      socket.on("close", () => {
        seen.closed = Date.now();
      });
    });
    await page.goto(document.path);
    await expect(documentEditor(page)).toContainText(SHOWS);
    await expect(connectedDot(page)).toHaveText("connected");
    await expect(documentEditor(page)).toHaveAttribute("contenteditable", "true");

    // The page's sends are held while it types, so what it types reaches no socket and is a saved
    // row alone. The hold is lifted before the revoke: a page that sends nothing hears nothing
    // back, and the provider closes a socket that stays silent, revoked or not.
    await page.evaluate(() => {
      window.__dispatchHoldSocketSends = true;
    });
    const before = new Set((await storedRows(page, document.id)).map(rowName));
    const typed = "Typed before the revoke and never sent.";
    await typeAtEnd(page, typed);
    let unsent: StoredEditRow[] = [];
    await expect
      .poll(
        async () => {
          unsent = (await storedRows(page, document.id)).filter((row) => !before.has(rowName(row)));
          return unsent.length;
        },
        { message: "the page saved a row for each character typed" }
      )
      .toBeGreaterThanOrEqual(typed.length);
    await page.evaluate(() => {
      window.__dispatchHoldSocketSends = undefined;
    });

    const open = documentSockets.filter(({ socket }) => !socket.isClosed());
    expect(open, "the page holds its document socket open").not.toEqual([]);
    await revoke(token);
    await expect
      .poll(() => open.every(({ socket }) => socket.isClosed()), {
        message: "the document socket open at the revoke closes",
        timeout: 40_000,
      })
      .toBe(true);
    // The provider closes a socket itself once it has received no frame for 30 s
    // (`messageReconnectTimeout`, @hocuspocus/provider), so a close sooner after the last frame is
    // the server's.
    for (const { closed, heard } of open) {
      expect(heard, "the document socket received a frame").toBeDefined();
      expect(closed, "the document socket's close was seen").toBeDefined();
      expect(
        (closed ?? 0) - (heard ?? 0),
        "the server closed the socket, not the provider's 30 s idle drop"
      ).toBeLessThan(30_000);
    }
    await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible({
      timeout: 40_000,
    });
    await rowsStay(page, document.id, unsent, "the text the page had not sent stays a saved row");
    expect(
      (await getArtifactText(document.id)).markdown,
      "the unsent text is not stored"
    ).not.toContain(typed);
  });
});

// SLOW(>=2s): two browser contexts, one on the server and one on the redirecting origin, each
// with a page load, and a link press and a navigation that the guard blocks.
test("an agent's page reaches no host but the server: a fetch and a socket it opens to another origin, and a redirect there, are aborted", async ({
  browser,
}) => {
  const other = await otherHost();
  const redirecting = await redirectingOrigin(other.origin);
  try {
    const token = await mint("The agent's page", ["person"]);
    await withAgentPage(browser, token, async (page) => {
      await page.goto("/");
      await expect(signedInAs(page)).toHaveText("Signed in as alice");

      const attempts = await page.evaluate(async (origin) => {
        const fetched = await fetch(`${origin}/fetched`).then(
          (response) => `answered ${response.status}`,
          (error: unknown) => `failed: ${String(error)}`
        );
        const outcome = Promise.withResolvers<string>();
        const opened = new window.WebSocket(`${origin.replace(/^http/u, "ws")}/socket`);
        opened.onopen = () => outcome.resolve("opened");
        opened.onclose = (event) => outcome.resolve(`closed ${event.code}`);
        const socket = await outcome.promise;
        return { fetched, socket };
      }, other.origin);
      expect(attempts.fetched, "the page's fetch to the other host fails").toMatch(/^failed: /u);
      expect(attempts.socket, "the page's socket to the other host closes unopened").toMatch(
        /^closed /u
      );
    });

    // A same-origin address that redirects to the other host, reached by a fetch, an image, a
    // link press and a navigation of a page whose origin is the redirecting server.
    let navigation = "";
    await withAgentPage(
      browser,
      token,
      async (page) => {
        await page.goto(`${redirecting.origin}/`);
        await page.evaluate(async () => {
          await fetch("/redirect-fetch").catch(() => undefined);
          const loaded = Promise.withResolvers<void>();
          const image = new Image();
          image.onload = () => loaded.resolve();
          image.onerror = () => loaded.resolve();
          image.src = "/redirect-image";
          await loaded.promise;
        });
        await Promise.all([
          page.waitForEvent(
            "framenavigated",
            (frame) => frame === page.mainFrame() && frame.url() !== `${redirecting.origin}/`
          ),
          page.getByRole("link", { name: "Through the redirect" }).click(),
        ]);
        navigation = await page.goto(`${redirecting.origin}/redirect-navigation`).then(
          () => "loaded",
          (error: unknown) => String(error)
        );
      },
      redirecting.origin
    );

    // The other host's record is read after a request of this process's own reaches it, so a
    // record that stays empty for every request cannot pass.
    await (await fetch(`${other.origin}/probe`)).text();
    expect(other.received(), "no request reaches the other host").toEqual(["GET /probe"]);
    expect(navigation, "the navigation through the redirect is blocked").toContain(
      "net::ERR_BLOCKED_BY_CLIENT"
    );
  } finally {
    await other.close();
    await redirecting.close();
  }
});
