/** @stack real an agent's headless browser on the page with its person's own agent token as its
 *  bearer and no cookie (e2e/bearer-browser.ts): the server resolves the bearer on the
 *  identity read, the document socket and the live socket as the API does, refuses a read-only
 *  bearer's live socket and edits, signs in nobody for a bearer without the person scope, and
 *  closes a revoked bearer's document socket at its next credential check; a personal bearer
 *  deletes and restores through the document's controls, and the context reaches no other host */
import { createServer, type IncomingMessage, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { setTimeout as sleep } from "node:timers/promises";

import { Y } from "@legion/proof-editor/sync-wire";
import type { Request, Response, WebSocket } from "@playwright/test";

import {
  baseUrl,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  userHeaders,
} from "./api";
import { openBearerContext } from "./bearer-browser";
import { connectedDot, documentEditor, typeAtEnd } from "./editor";
import { answerOf, rowName, rowsStay, type StoredEditRow, storedRows } from "./kept-edits";
import { setDocumentDeleteFlag } from "./safe-delete";
import { type Browser, type BrowserContext, expect, type Page, test } from "./test";

declare global {
  interface Window {
    __dispatchHoldSocketSends?: boolean;
  }
}

const SHOWS = "Written before the agent opened it.";

const WATCH_MS = 3000;

test.beforeEach(() => setDocumentDeleteFlag("a", "on"));
test.afterEach(() => setDocumentDeleteFlag("a", "off"));

interface MintedToken {
  readonly id: string;
  readonly token: string;
}

async function mint(name: string, scopes: readonly string[]): Promise<MintedToken> {
  const response = await fetch(new URL("/api/v2/me/agent-tokens", baseUrl), {
    body: JSON.stringify({ name, scopes }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.status, `the mint of ${name}: ${await response.clone().text()}`).toBe(201);
  return (await response.json()) as MintedToken;
}

async function revoke(token: MintedToken): Promise<void> {
  const response = await fetch(new URL(`/api/v2/tokens/${token.id}`, baseUrl), {
    headers: await userHeaders("alice"),
    method: "DELETE",
  });
  expect(response.ok, `the revoke of the bearer: ${response.status} ${await response.text()}`).toBe(
    true
  );
}

async function agentDocument(): Promise<{ readonly id: string; readonly path: string }> {
  await createProject({ key: "AGENT", name: "Agent pages" });
  const issue = await createIssue({ project: "AGENT", title: "The agent's page" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: `${SHOWS}\n`,
    name: "Notes",
  });
  return { id: artifact.id, path: `/issues/${issue.key}/artifacts/${artifact.slug}` };
}

async function withAgentPage(
  browser: Browser,
  token: MintedToken,
  use: (page: Page, context: BrowserContext) => Promise<void>,
  origin = baseUrl
): Promise<void> {
  const context = await openBearerContext(browser, { bearer: token.token, origin });
  try {
    const page = await context.newPage();
    const opened: string[] = [];
    openedSockets.set(page, opened);
    page.on("websocket", (socket) => opened.push(socket.url()));
    await use(page, context);
  } finally {
    await context.close();
  }
}

function signedInAs(page: Page) {
  return page.getByText(/^Signed in as \S+$/u);
}

function bearerRecord(
  page: Page,
  bearer: string
): () => Promise<{ sent: number; unbearing: string[]; refused: string[] }> {
  const server = new URL(baseUrl).origin;
  const sent: Request[] = [];
  page.on("request", (request) => {
    if (new URL(request.url()).origin === server) sent.push(request);
  });
  const answered: Promise<{ code: string; response: Response }>[] = [];
  page.on("response", (response) => {
    if (response.status() === 401 || response.status() === 409) {
      answered.push(answerOf(response).then(({ code }) => ({ code, response })));
    }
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
    for (const { code, response } of await Promise.all(answered)) {
      if (response.status() === 401 || code === "409 LOGIN_CHANGED") {
        refused.push(line(response.request(), code));
      }
    }
    return { refused, sent: sent.length, unbearing };
  };
}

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

async function newParagraph(id: string, text: string): Promise<number[]> {
  const response = await fetch(new URL(`/api/v1/artifacts/${id}/_test/yjs-state`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, "GET .../_test/yjs-state answered").toBe(200);
  const { live, stored } = (await response.json()) as {
    live: string | null;
    stored: string | null;
  };
  const state = live ?? stored;
  if (state === null) throw new Error(`the server holds no state of document ${id}`);
  const doc = new Y.Doc();
  try {
    Y.applyUpdate(doc, Uint8Array.from(Buffer.from(state, "base64")));
    const before = Y.encodeStateVector(doc);
    doc.transact(() => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText(text)]);
      doc.getXmlFragment("prosemirror").push([paragraph]);
    });
    return [...Y.encodeStateAsUpdate(doc, before)];
  } finally {
    doc.destroy();
  }
}

async function sendOverPageSocket(
  page: Page,
  artifactId: string,
  update: number[]
): Promise<string> {
  const address = documentSocketAddress(page, artifactId).href;
  return await page.evaluate(
    ({ address, artifactId, update }) => {
      const varUint = (out: number[], value: number) => {
        let rest = value;
        while (rest > 127) {
          out.push((rest & 127) | 128);
          rest = Math.floor(rest / 128);
        }
        out.push(rest);
      };
      const bytes = (out: number[], value: Uint8Array) => {
        varUint(out, value.length);
        for (const byte of value) out.push(byte);
      };
      const frame = (build: (out: number[]) => void) => {
        const out: number[] = [];
        bytes(out, new TextEncoder().encode(artifactId));
        build(out);
        return Uint8Array.from(out);
      };
      const readUint = (data: Uint8Array, at: number): [number, number] => {
        let value = 0;
        let scale = 1;
        let next = at;
        for (;;) {
          const byte = data[next++] ?? 0;
          value += (byte & 127) * scale;
          if (byte < 128) return [value, next];
          scale *= 128;
        }
      };
      const schemaVersion = new URL(address).searchParams.get("schema_version") ?? "";
      const socket = new globalThis.WebSocket(address);
      socket.binaryType = "arraybuffer";
      const done = Promise.withResolvers<string>();
      socket.onopen = () => {
        socket.send(
          frame((out) => {
            varUint(out, 2);
            varUint(out, 0);
            bytes(out, new TextEncoder().encode(schemaVersion));
          })
        );
        socket.send(
          frame((out) => {
            varUint(out, 0);
            varUint(out, 0);
            bytes(out, Uint8Array.of(0));
          })
        );
      };
      let scope = "none";
      let sent = false;
      const answers: string[] = [];
      socket.onmessage = (event) => {
        const data = new Uint8Array(event.data as ArrayBuffer);
        const [nameLength, nameEnd] = readUint(data, 0);
        const [type, typeEnd] = readUint(data, nameEnd + nameLength);
        if (type === 2) {
          const [kind, kindEnd] = readUint(data, typeEnd);
          if (kind === 2) {
            const [length, start] = readUint(data, kindEnd);
            scope = new TextDecoder().decode(data.slice(start, start + length));
          }
          return;
        }
        if (sent) {
          if (type === 8) answers.push(`8:${readUint(data, typeEnd)[0]}`);
          else if (type === 7) answers.push("7");
          return;
        }
        if (type !== 0 || readUint(data, typeEnd)[0] !== 1) return;
        sent = true;
        socket.send(
          frame((out) => {
            varUint(out, 0);
            varUint(out, 2);
            bytes(out, Uint8Array.from(update));
          })
        );
        setTimeout(() => {
          socket.onclose = null;
          socket.close();
          done.resolve(`sent ${scope} [${answers.join(" ")}]`);
        }, 1000);
      };
      socket.onclose = (event) => done.resolve(`closed ${event.code}`);
      setTimeout(() => done.resolve("no SyncStep2 within 30 s"), 30_000);
      return done.promise;
    },
    { address, artifactId, update }
  );
}

const openedSockets = new WeakMap<Page, string[]>();

function documentSocketAddress(page: Page, artifactId: string): URL {
  const path = `/ws/doc/${encodeURIComponent(artifactId)}`;
  const address = (openedSockets.get(page) ?? [])
    .map((name) => new URL(name))
    .find((url) => url.pathname === path);
  if (address === undefined) throw new Error(`the page opened no document socket to ${path}`);
  return address;
}

// SLOW(>=2s): a page load of the document, its typing, and the stored text read until it holds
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

    const sentText = "Sent over a socket of the agent's page.";
    expect(
      await sendOverPageSocket(page, document.id, await newParagraph(document.id, sentText)),
      "the writing page's own socket joined read-write and its update was answered 1"
    ).toMatch(/^sent read-write \[.*8:1/u);
    await expect
      .poll(async () => (await getArtifactText(document.id)).markdown, {
        message: "the stored text holds the paragraph the page's own socket sent",
      })
      .toContain(sentText);
  });
});

// SLOW(>=2s): the bearer page loads the document and waits for the delete and restore to be drawn.
test("an agent's clean-cookie page deletes and restores a written document with its personal bearer", async ({
  browser,
}) => {
  const document = await agentDocument();
  const token = await mint("The agent's delete and restore", ["person"]);
  await withAgentPage(browser, token, async (page, context) => {
    await page.goto(document.path);
    await expect(signedInAs(page)).toHaveText("Signed in as alice");
    await expect(documentEditor(page)).toContainText(SHOWS);
    expect(await context.cookies(), "the agent starts with no cookie").toEqual([]);

    const answerTo = (method: string, path: string) =>
      page.waitForResponse(
        (response) =>
          response.request().method() === method && new URL(response.url()).pathname === path
      );
    const artifactPath = `/api/v1/artifacts/${document.id}`;
    await page
      .getByTestId("artifact-header")
      .getByRole("button", { name: "Delete", exact: true })
      .click();
    const confirmation = page.getByRole("dialog", { name: "Delete Notes?" });
    const [deleted] = await Promise.all([
      answerTo("DELETE", `/api/v2/artifacts/${document.id}`),
      confirmation.getByRole("button", { name: "Delete", exact: true }).click(),
    ]);
    expect(deleted.status(), "Delete succeeds under the personal bearer").toBe(204);
    const deletedPage = page.getByTestId("deleted-document");
    await expect(deletedPage).toBeVisible();
    await expect(documentEditor(page)).toHaveCount(0);
    const read = await page.evaluate(async (path) => {
      const response = await fetch(`${path}/text`);
      const { code } = (await response.json()) as { code?: string };
      return { code, status: response.status };
    }, artifactPath);
    expect(read, "the deleted document's text read is refused").toEqual({
      code: "ARTIFACT_DELETED",
      status: 410,
    });

    const [restored] = await Promise.all([
      answerTo("POST", `${artifactPath}/restores`),
      deletedPage.getByRole("button", { name: "Restore", exact: true }).click(),
    ]);
    expect(restored.status(), "Restore succeeds under the personal bearer").toBe(200);
    await expect(deletedPage).toHaveCount(0);
    await expect(documentEditor(page)).toContainText(SHOWS);
    expect((await getArtifactText(document.id)).delete_count, "restore kept the delete count").toBe(
      1
    );

    for (const response of [deleted, restored]) {
      const request = response.request();
      const method = request.method();
      expect(
        (await request.headerValue("authorization")) === `Bearer ${token.token}`,
        `${method} used the personal bearer`
      ).toBe(true);
      expect(await request.headerValue("cookie"), `${method} sent no cookie`).toBeNull();
      expect(await response.headerValue("set-cookie"), `${method} set no cookie`).toBeNull();
    }
    expect(await context.cookies(), "the agent ends with no cookie").toEqual([]);
  }).finally(() => revoke(token));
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
    const sentText = "Sent over a socket of the read-only page.";
    expect(
      await sendOverPageSocket(page, document.id, await newParagraph(document.id, sentText)),
      "the read-only page's own socket joined, not read-write, and its update was not answered 1"
    ).toMatch(/^sent (?!read-write)\S+ \[(?!.*8:1)/u);
    for (const deadline = Date.now() + WATCH_MS; Date.now() < deadline; ) {
      expect((await getArtifactText(document.id)).markdown, "nothing typed or sent is stored").toBe(
        before
      );
      expect(await storedRows(page, document.id), "the page saved no row of its typing").toEqual(
        []
      );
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

// SLOW(>=2s): the server checks each socket's credential once a second by default, independently
test("a revoked bearer's document socket closes, and the text its page had not sent stays a saved row", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const document = await agentDocument();
  const token = await mint("The agent's page", ["person"]);
  await withAgentPage(browser, token, async (page) => {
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
      .poll(
        () =>
          open.every(
            ({ closed, heard }) =>
              closed !== undefined && heard !== undefined && closed - heard < 30_000
          ),
        { message: "the document socket open at the revoke closes", timeout: 40_000 }
      )
      .toBe(true)
      .finally(() =>
        test.info().attach("document socket close timings", {
          body: JSON.stringify(open.map(({ closed, heard }) => ({ closed, heard }))),
          contentType: "application/json",
        })
      );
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
test("an agent's page reaches no host but the server: a fetch and a socket it opens to another origin, and a redirect there, are aborted", async ({
  browser,
}) => {
  const other = await otherHost();
  const redirecting = await redirectingOrigin(other.origin);
  let direct: { fetched: string; socket: string } | undefined;
  try {
    const token = await mint("The agent's page", ["person"]);
    await withAgentPage(browser, token, async (page) => {
      await page.goto("/");
      await expect(signedInAs(page)).toHaveText("Signed in as alice");

      direct = await page.evaluate(async (origin) => {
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
    });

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

    await (await fetch(`${other.origin}/probe`)).text();
    expect(other.received(), "no request reaches the other host").toEqual(["GET /probe"]);
    expect(direct?.fetched, "the page's fetch to the other host fails").toMatch(/^failed: /u);
    expect(direct?.socket, "the page's socket to the other host closes unopened").toMatch(
      /^closed /u
    );
    expect(navigation, "the navigation through the redirect is blocked").toContain(
      "net::ERR_BLOCKED_BY_CLIENT"
    );
  } finally {
    await other.close();
    await redirecting.close();
  }
});
