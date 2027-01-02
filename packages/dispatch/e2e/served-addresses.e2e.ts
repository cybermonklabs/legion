/** @stack real
 *  Which links are references is the origin list the server's /auth/whoami names, one list at
 *  every Host the server answers, and the row reads it under two servers started with two lists,
 *  where a recording would answer one list for both. */

import { randomBytes, randomUUID } from "node:crypto";
import { createWriteStream, existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import type { Readable } from "node:stream";
import { text } from "node:stream/consumers";
import { fileURLToPath } from "node:url";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { expect, type Locator, type Page, test } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { chromiumLaunch } from "./chromium-network";
import { connectedDot, documentEditor } from "./editor";
import { dispatchListening, printedPort } from "./harness-listeners";
import { harnessPorts, stackValue, withoutHarnessPort } from "./harness-ports";
import { oidcSignIn } from "./harness-signin";
import { keepTodaysIssuePage } from "./issue-page-option";
import { Supervisor } from "./local-instance-support";
import { createServerDatabase, dropDatabase } from "./psql";

const canonical = "https://a.example.test";
const served = "https://b.example.test";
const former = "https://old.example.test";
const other = "https://other.example.test";

const person = oidcSignIn.person;

const labels: Record<string, string> = {
  [canonical]: "At the canonical address",
  [served]: "At the served address",
  [former]: "At the former address",
  [other]: "At another host",
};

const dispatchPackage = fileURLToPath(new URL("..", import.meta.url));
const heldPortScript = fileURLToPath(
  new URL("../../../scripts/e2e/lib/held-port.py", import.meta.url)
);
const script = (name: string) => fileURLToPath(new URL(`./${name}`, import.meta.url));
const rigPrefix = "served-addresses-";
const keeperSocket = "server.sock";

function rigDirectory(): string {
  const root = socketRoot("served-addresses.e2e.ts's port keeper", (root) =>
    socketPathRefusal(join(root, `${rigPrefix}XXXXXX`, keeperSocket))
  );
  return mkdtempSync(join(root, rigPrefix));
}

const tailLines = 20;

interface ServedAddressesRig {
  readonly keeper: string;
  readonly serverPort: number;
  readonly proxyPort: number;
  readonly issuer: string;
  readonly clientSecret: string;
}

function reported<T>(
  supervisor: Supervisor,
  name: string,
  argv: readonly string[],
  env: NodeJS.ProcessEnv,
  report: (line: string) => T | undefined,
  log?: string
): Promise<T> {
  const running = supervisor.startPiped(name, argv, dispatchPackage, env);
  const file = log === undefined ? undefined : createWriteStream(log);
  const tail: string[] = [];
  const found = Promise.withResolvers<T>();
  let value: T | undefined;
  const see = (line: string) => {
    tail.push(line);
    if (tail.length > tailLines) tail.shift();
    if (value !== undefined) return;
    value = report(line);
    if (value !== undefined) found.resolve(value);
  };
  const read = async (stream: Readable) => {
    const decoder = new TextDecoder();
    let partial = "";
    for await (const chunk of stream as AsyncIterable<Uint8Array>) {
      file?.write(chunk);
      const lines = (partial + decoder.decode(chunk, { stream: true })).split("\n");
      partial = lines.pop() ?? "";
      for (const line of lines) see(line);
    }
    partial += decoder.decode();
    if (partial !== "") see(partial);
  };
  void Promise.allSettled([read(running.child.stdout), read(running.child.stderr)]).then(
    async () => {
      file?.end();
      if (value !== undefined) return;
      const code = await running.exited.catch((error: unknown) => String(error));
      found.reject(
        new Error(
          `${name} exited ${code ?? running.child.signalCode} before it reported:\n${tail.join("\n")}`
        )
      );
    }
  );
  return found.promise;
}

const servedTest = test.extend<Record<never, never>, { rig: ServedAddressesRig }>({
  rig: [
    // biome-ignore lint/correctness/noEmptyPattern: the rig takes no other fixture.
    async ({}, use) => {
      const supervisor = new Supervisor();
      const dir = rigDirectory();
      try {
        const portFile = join(dir, "server.port");
        const keeper = join(dir, keeperSocket);
        const kept = supervisor.startPiped(
          "the port keeper",
          ["python3", heldPortScript, "keep", "--port-file", portFile, "--socket", keeper],
          dispatchPackage,
          process.env
        );
        const keeperError = text(kept.child.stderr).catch(() => "");
        void text(kept.child.stdout).catch(() => "");
        await expect
          .poll(
            () =>
              existsSync(portFile) ||
              kept.child.exitCode !== null ||
              kept.child.signalCode !== null,
            { timeout: 30_000 }
          )
          .toBe(true);
        if (!existsSync(portFile)) {
          throw new Error(
            `the port keeper exited ${kept.child.exitCode ?? kept.child.signalCode}: ${(await keeperError).trim()}`
          );
        }
        const serverPort = Number(readFileSync(portFile, "utf8").trim());
        const hosts = [canonical, served, former, other].map((origin) => new URL(origin).hostname);
        const proxyPort = await reported(
          supervisor,
          "the served-hosts proxy",
          ["bun", script("served-hosts-proxy.ts"), String(serverPort), ...hosts],
          process.env,
          printedPort(/^served-hosts proxy listening port=(\d+) /)
        );
        const clientSecret = randomBytes(32).toString("base64url");
        const issuer = await reported(
          supervisor,
          "the dev OIDC issuer",
          ["bash", script("run-signin-issuer.sh")],
          {
            ...withoutHarnessPort("signinIssuer"),
            DISPATCH_E2E_SIGNIN: "oidc",
            DISPATCH_E2E_SIGNIN_AS: person,
            DISPATCH_E2E_SIGNIN_CALLBACK: `${served}/auth/callback`,
            DISPATCH_E2E_SIGNIN_CLIENT_ID: oidcSignIn.clientId,
            DISPATCH_E2E_SIGNIN_CLIENT_SECRET: clientSecret,
            DISPATCH_E2E_SIGNIN_GROUP: oidcSignIn.group,
          },
          (line) => /issuer listening url=(http:\/\/127\.0\.0\.1:\d+)$/.exec(line)?.[1]
        );
        await use({ clientSecret, issuer, keeper, proxyPort, serverPort });
      } finally {
        await supervisor.stop();
        rmSync(dir, { force: true, recursive: true });
      }
    },
    { scope: "worker", timeout: 600_000 },
  ],
  launchOptions: [
    async ({ rig }, use) => {
      await use(
        chromiumLaunch({
          args: [`--host-resolver-rules=MAP *.example.test 127.0.0.1:${rig.proxyPort}`],
        })
      );
    },
    { scope: "worker" },
  ],
});

function stackInputs(database: string): NodeJS.ProcessEnv {
  const env = withoutHarnessPort("dispatch");
  delete env.DISPATCH_E2E_FILE_STORE_ENDPOINT;
  delete env.DISPATCH_E2E_EMBEDDER;
  delete env.DISPATCH_E2E_ACCESS_ISSUER;
  const ports = harnessPorts();
  for (const [variable, port] of [
    ["FAKE_BROKER_PORT", ports.fakeBroker.port],
    ["FAKE_ENVOY_PORT", ports.fakeEnvoy.port],
    ["FAKE_GITHUB_PORT", ports.fakeGithub.port],
  ] as const) {
    if (port !== 0) env[variable] = String(port);
  }
  const stacks = stackValue(process.env, "DISPATCH_E2E_STACK_COUNT");
  if (stacks !== undefined) env.DISPATCH_E2E_STACK_COUNT = stacks;
  return { ...env, DATABASE_URL: database };
}

async function startServer(
  rig: ServedAddressesRig,
  database: string,
  signingKey: string,
  formerOrigins: string | undefined,
  log: string
): Promise<Supervisor> {
  const supervisor = new Supervisor();
  const name = `the Dispatch server ${formerOrigins === undefined ? "with no former address" : `whose former address is ${formerOrigins}`}`;
  try {
    await reported(
      supervisor,
      name,
      ["bash", script("run-server.sh")],
      {
        ...stackInputs(database),
        DISPATCH_E2E_LISTEN_FROM: rig.keeper,
        DISPATCH_E2E_SERVER_URL: canonical,
        DISPATCH_E2E_SIGNIN: "oidc",
        DISPATCH_E2E_SIGNIN_CLIENT_ID: oidcSignIn.clientId,
        DISPATCH_E2E_SIGNIN_CLIENT_SECRET: rig.clientSecret,
        DISPATCH_E2E_SIGNIN_GROUP: oidcSignIn.group,
        DISPATCH_E2E_SIGNIN_ISSUER_PORT: new URL(rig.issuer).port,
        DISPATCH_E2E_SIGNING_KEY: signingKey,
        DISPATCH_SERVED_ORIGINS: served,
        ...(formerOrigins === undefined ? {} : { DISPATCH_FORMER_ORIGINS: formerOrigins }),
      },
      dispatchListening,
      log
    );
    await expect
      .poll(
        async () => {
          const answer = await fetch(`http://127.0.0.1:${rig.serverPort}/healthz`, {
            signal: AbortSignal.timeout(5_000),
          }).catch(() => undefined);
          return answer?.status;
        },
        { message: `${name} answers 200 at /healthz`, timeout: 30_000 }
      )
      .toBe(200);
  } catch (error) {
    await supervisor.stop();
    throw error;
  }
  return supervisor;
}

async function signIn(page: Page, issuer: string): Promise<void> {
  await page.goto(`${served}/`);
  const answered = page.waitForResponse((response) => {
    const { origin, pathname } = new URL(response.url());
    return (
      (origin === served && pathname === "/auth/callback") ||
      (origin === issuer && response.status() >= 400)
    );
  });
  await page.getByRole("link", { name: "Sign in with Google" }).click({ noWaitAfter: true });
  const answer = await answered;
  if (new URL(answer.url()).origin === issuer) {
    throw new Error(
      `the issuer answered the sign-in at ${served} ${answer.status()}: ${(await answer.text()).trim()}`
    );
  }
  const why = answer.status() === 302 ? "" : ` ${await answer.text()}`;
  expect(answer.status(), `/auth/callback for ${person} answered ${answer.status()}${why}`).toBe(
    302
  );
}

function paragraphOf(editor: Locator, origin: string): Locator {
  return editor.locator("p").filter({ hasText: `${labels[origin]}:` });
}

async function openDocument(page: Page, issueKey: string): Promise<Locator> {
  await page.goto(`${served}/issues/${issueKey}/spec`);
  const editor = documentEditor(page);
  for (const label of Object.values(labels)) await expect(editor).toContainText(label);
  await expect(connectedDot(page)).toHaveText("connected");
  return editor;
}

function databaseUrl(url: string, name: string): string {
  const parts = /^(postgres(?:ql)?:\/\/[^/?#]*)(?:\/[^?#]*)?([?#][\s\S]*)?$/.exec(url);
  if (parts === null) throw new Error("this stack's DATABASE_URL is no postgres:// URL");
  return `${parts[1]}/${name}${parts[2] ?? ""}`;
}

servedTest.skip(
  Boolean(process.env.PLAYWRIGHT_BASE_URL),
  "it starts servers of its own on this stack's Postgres, which a deployed run has none of"
);

// SLOW(>=2s): it starts a Dispatch server twice.
servedTest(
  "a link at a served or former address opens at the page's own origin, and is an ordinary link under a server that lists no former address, and a page draws at a host that no setting names",
  async ({ browser, rig }, testInfo) => {
    const stackDatabase = stackValue(process.env, "DATABASE_URL");
    if (stackDatabase === undefined) throw new Error("this stack names no DATABASE_URL");
    const name = `served_addresses_${randomUUID().replaceAll("-", "_")}`;
    const database = databaseUrl(stackDatabase, name);
    const signingKey = randomBytes(32).toString("base64url");
    const servers: Supervisor[] = [];
    const context = await browser.newContext({ ignoreHTTPSErrors: true });
    await keepTodaysIssuePage(context, person);
    try {
      await createServerDatabase(stackDatabase, name);
      servers.push(
        await startServer(
          rig,
          database,
          signingKey,
          former,
          testInfo.outputPath("dispatch-with-former.log")
        )
      );
      const page = await context.newPage();
      await signIn(page, rig.issuer);

      const agent = { as: "agent", baseUrl: `http://127.0.0.1:${rig.serverPort}` } as const;
      await createProject(
        { default_assignee: person, key: "SRV", name: "Served addresses" },
        agent
      );
      const target = await createIssue(
        { force: true, project: "SRV", title: "The issue every link names" },
        agent
      );
      const path = `/issues/${target.key}`;
      const document = await createIssue(
        {
          force: true,
          project: "SRV",
          spec: Object.entries(labels)
            .map(([origin, label]) => `${label}: ${origin}${path}`)
            .join("\n\n"),
          title: "The document that links to it",
        },
        agent
      );

      let editor = await openDocument(page, document.key);
      for (const origin of [canonical, served, former]) {
        await expect(
          paragraphOf(editor, origin).locator(".dispatch-reference"),
          `the link at ${origin} is a reference to ${target.key}`
        ).toHaveAttribute("data-dispatch-ref", `dispatch://${target.key}`);
      }
      const elsewhere = paragraphOf(editor, other);
      await expect(elsewhere.getByRole("link", { name: `${other}${path}` })).toHaveAttribute(
        "href",
        `${other}${path}`
      );
      await expect(elsewhere.locator(".dispatch-reference")).toHaveCount(0);

      await paragraphOf(editor, former).locator(".dispatch-reference").click();
      await expect(page).toHaveURL(`${served}${path}/conversation`);
      await expect(page.getByRole("heading", { name: target.title }).first()).toBeVisible();

      await page.close();
      await servers[0].stop();
      servers.push(
        await startServer(
          rig,
          database,
          signingKey,
          undefined,
          testInfo.outputPath("dispatch-without-former.log")
        )
      );
      const reopened = await context.newPage();
      editor = await openDocument(reopened, document.key);
      await expect(
        paragraphOf(editor, canonical).locator(".dispatch-reference"),
        `the link at ${canonical} is still a reference to ${target.key}`
      ).toHaveAttribute("data-dispatch-ref", `dispatch://${target.key}`);
      const old = paragraphOf(editor, former);
      await expect(old.getByRole("link", { name: `${former}${path}` })).toHaveAttribute(
        "href",
        `${former}${path}`
      );
      await expect(old.locator(".dispatch-reference")).toHaveCount(0);

      const unnamed = await context.newPage();
      const answer = await unnamed.goto(other);
      expect(answer?.headers()["content-security-policy"]).toContain(
        ` ${new URL(other).host}/assets/ `
      );
      await expect(unnamed.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    } finally {
      await context.close();
      for (const server of servers) await server.stop();
      await dropDatabase(stackDatabase, name);
    }
  }
);
