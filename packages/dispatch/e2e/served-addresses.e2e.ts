/** Which links are references is the origin list the server's /auth/whoami names, one list at
 *  every Host the server answers, and the row reads it under two servers started with two lists,
 *  where a recording would answer one list for both. */

import { randomBytes, randomUUID } from "node:crypto";
import { createWriteStream, existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Readable } from "node:stream";
import { text } from "node:stream/consumers";
import { fileURLToPath } from "node:url";
import { expect, type Locator, type Page, test } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { connectedDot, documentEditor } from "./editor";
import {
  createStackDatabase,
  dropStackDatabase,
  type LaunchedStacks,
  startLauncher,
} from "./harness-launcher";
import { harnessPorts, stackValue, withoutHarnessPort } from "./harness-ports";
import { oidcSignIn } from "./harness-signin";
import { Supervisor } from "./local-instance-support";

/**
 * A link at an address a Dispatch server answers at, or answered at before, is a reference in the
 * web page, and opens at the page's own origin (dispatch://INFRA-5491, c-l-refs). The page knows
 * those addresses only from the server's `GET /auth/whoami` answer, read at run time: the same web
 * build reads a link at a former address as a reference under a server that lists that address,
 * and as an ordinary link under one that does not.
 *
 * Each row stands on the real stack because what decides it is the server: the origins its
 * `/auth/whoami` names, the same list at whichever of its addresses the request came to. So the
 * rows start servers of their own (`dispatch-stack --components dispatch --listen-from <keeper>`,
 * with `DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS`) at the canonical address
 * https://a.example.test, behind a TLS front door of this file's own (`e2e/served-hosts-proxy.ts`)
 * that keeps each request's `Host`. Chromium maps every `*.example.test` host to that front door
 * (`--host-resolver-rules`), so a page opened at https://b.example.test is at that address for the
 * browser and for the server alike, and its context ignores the front door's throwaway certificate.
 * A person signs in there through the dev OIDC issuer (`dispatch-stack --components signin`), as
 * under `DISPATCH_E2E_SIGNIN=oidc` (`e2e/harness-signin.ts`), whose one callback for Dispatch's
 * client is the served address's.
 * A server refuses to start beside a live server process of its database that signs cookies with
 * another key, so the rows' servers cannot share the stack's database with the stack's own server:
 * each row makes a database of its own on the stack's Postgres and drops it at its end. That is why
 * this file keeps Playwright's own `test` rather than the suite's (e2e/test.ts), whose reset empties
 * the stack's database, which these rows never read.
 *
 * The row carries no `@pr` tag, so it runs on the full lane (the merge queue's run and the
 * nightly) and not on the pull-request lane: that lane is at its budget of 150 real-stack rows,
 * which `e2e/__tests__/pull-request-lane.test.ts` holds it to.
 */

/** The canonical address of the rows' servers (`DISPATCH_SERVER_URL`). */
const canonical = "https://a.example.test";
/** The address they answer at beside it (`DISPATCH_SERVED_ORIGINS`), where the page is opened. */
const served = "https://b.example.test";
/** The address the first server answered at before (`DISPATCH_FORMER_ORIGINS`). */
const former = "https://old.example.test";
/** An address that is none of a server's. */
const other = "https://other.example.test";

/** The person the issuer signs in at every authorization (`--sign-in-as`), a member of the
 *  sign-in pool group the servers admit. */
const person = oidcSignIn.person;

/** The words that open each paragraph of the document the row writes, one paragraph per address. */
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

/** How many of a process's last lines a refusal quotes. */
const tailLines = 20;

/** What every row of this file stands on, started once per worker: Chromium's `launchOptions`
 *  name the front door's port, and a browser is launched once per worker. */
interface ServedAddressesRig {
  /** The unix socket of the `held-port.py keep` that holds the port each row's servers serve on
   *  in turn (`dispatch-stack --listen-from`), so the front door forwards to one port whichever
   *  server is up. */
  readonly keeper: string;
  /** That port, which the rows' API calls reach directly, past the front door. */
  readonly serverPort: number;
  /** The front door's port, which Chromium maps every example host to. */
  readonly proxyPort: number;
  /** The dev OIDC issuer's origin, and the secret of Dispatch's client there. */
  readonly issuer: string;
  readonly clientSecret: string;
}

/** Starts `argv` under `supervisor` in `env`, from this package's directory, and answers the first
 *  line of its output that `report` matches. Both of its streams are read to their end, so a full
 *  pipe never stops it, and copied to `log` where one is named. A process whose output ends before
 *  such a line is refused, naming how it exited and its last lines. */
function reported(
  supervisor: Supervisor,
  name: string,
  argv: readonly string[],
  env: NodeJS.ProcessEnv,
  report: RegExp,
  log?: string
): Promise<RegExpExecArray> {
  const running = supervisor.startPiped(name, argv, dispatchPackage, env);
  const file = log === undefined ? undefined : createWriteStream(log);
  const tail: string[] = [];
  const found = Promise.withResolvers<RegExpExecArray>();
  let match: RegExpExecArray | null = null;
  const see = (line: string) => {
    tail.push(line);
    if (tail.length > tailLines) tail.shift();
    if (match !== null) return;
    match = report.exec(line);
    if (match !== null) found.resolve(match);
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
      if (match !== null) return;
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
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the rig takes no other fixture.
    async ({}, use) => {
      const supervisor = new Supervisor();
      let issuerLauncher: LaunchedStacks | undefined;
      const dir = mkdtempSync(join(tmpdir(), "served-addresses-"));
      try {
        const portFile = join(dir, "server.port");
        const keeper = join(dir, "server.sock");
        const kept = supervisor.startPiped(
          "the port keeper",
          ["python3", heldPortScript, "keep", "--port-file", portFile, "--socket", keeper],
          dispatchPackage,
          process.env
        );
        const keeperError = text(kept.child.stderr).catch(() => "");
        void text(kept.child.stdout).catch(() => "");
        // The keeper writes the file through a rename once it serves its socket, so a file that
        // exists holds the whole port.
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
        const [, proxyPort] = await reported(
          supervisor,
          "the served-hosts proxy",
          ["bun", script("served-hosts-proxy.ts"), String(serverPort), ...hosts],
          process.env,
          /^served-hosts proxy listening port=(\d+) /
        );
        // The issuer takes one callback for Dispatch's client, exactly: the served address's,
        // where the rows sign in. `dispatch-stack` builds binaries on first start when
        // `DISPATCH_E2E_BIN_DIR` is unset, which the fixture's ten-minute timeout below covers.
        const clientSecret = randomBytes(32).toString("base64url");
        const issuerEnv: NodeJS.ProcessEnv = {
          ...withoutHarnessPort("signinIssuer"),
          DISPATCH_E2E_PROCESSES: "1",
          DISPATCH_E2E_SIGNIN: "oidc",
          DISPATCH_E2E_SIGNIN_AS: person,
          DISPATCH_E2E_SIGNIN_CALLBACK: `${served}/auth/callback`,
          DISPATCH_E2E_SIGNIN_CLIENT_ID: oidcSignIn.clientId,
          DISPATCH_E2E_SIGNIN_CLIENT_SECRET: clientSecret,
          DISPATCH_E2E_SIGNIN_GROUP: oidcSignIn.group,
        };
        delete issuerEnv.DATABASE_URL;
        delete issuerEnv.DEV_OIDC_ISSUER_PORT;
        delete issuerEnv.PLAYWRIGHT_BASE_URL;
        issuerLauncher = await startLauncher({
          components: ["signin"],
          env: issuerEnv,
          stacks: 1,
        });
        const issuerPort = issuerLauncher.stacks[0]?.env.DISPATCH_E2E_SIGNIN_ISSUER_PORT;
        if (!issuerPort) {
          throw new Error(
            "dispatch-stack --components signin reported no DISPATCH_E2E_SIGNIN_ISSUER_PORT"
          );
        }
        const issuer = `http://127.0.0.1:${issuerPort}`;
        await use({ clientSecret, issuer, keeper, proxyPort: Number(proxyPort), serverPort });
      } finally {
        await issuerLauncher?.stop();
        await supervisor.stop();
        rmSync(dir, { force: true, recursive: true });
      }
    },
    { scope: "worker", timeout: 600_000 },
  ],
  launchOptions: [
    async ({ rig }, use) => {
      await use({ args: [`--host-resolver-rules=MAP *.example.test 127.0.0.1:${rig.proxyPort}`] });
    },
    { scope: "worker" },
  ],
});

/** What `dispatch-stack --components dispatch` reads of this worker's stack, under the plain names
 *  a pooled run carries in its manifest alone: its fakes' ports. The database is `database`, the
 *  row's own, and the stack's own port is left out, since a row's server serves on the rig's
 *  keeper (`--listen-from`). The rows' servers keep no file, embed nothing and verify no service
 *  account, so a run that gives its stack a file store, an embedder or an access issuer gives them
 *  none. */
function stackInputs(database: string): NodeJS.ProcessEnv {
  const env = withoutHarnessPort("dispatch");
  delete env.DEV_OIDC_ISSUER_PORT;
  delete env.DISPATCH_E2E_PORT_A;
  delete env.DISPATCH_E2E_PORT_B;
  delete env.REAL_BROKER_PORT;
  delete env.PLAIN_HTTP_PORT;
  delete env.FAKE_EMBEDDER_PORT;
  delete env.DISPATCH_E2E_FILE_STORE_ENDPOINT;
  delete env.DISPATCH_E2E_FILE_STORE_BUCKET;
  delete env.DISPATCH_E2E_EMBEDDER;
  delete env.DISPATCH_E2E_ACCESS_ISSUER;
  delete env.DISPATCH_FORMER_ORIGINS;
  const ports = harnessPorts();
  for (const [variable, port] of [
    ["FAKE_BROKER_PORT", ports.fakeBroker.port],
    ["FAKE_ENVOY_PORT", ports.fakeEnvoy.port],
    ["FAKE_GITHUB_PORT", ports.fakeGithub.port],
  ] as const) {
    if (port !== 0) env[variable] = String(port);
  }
  return { ...env, DATABASE_URL: database };
}

/** Starts a Dispatch server on `database` at the canonical address on the rig's port, signing
 *  people in through the rig's issuer with `signingKey`, serving `served` and naming
 *  `formerOrigins` as its former addresses (none when undefined), and returns the launcher that
 *  stops it once `/healthz` answers. Its output goes to `<logDir>/dispatch.log`. */
async function startServer(
  rig: ServedAddressesRig,
  database: string,
  signingKey: string,
  formerOrigins: string | undefined,
  logDir: string
): Promise<LaunchedStacks> {
  return startLauncher({
    components: ["dispatch"],
    env: {
      ...stackInputs(database),
      DISPATCH_E2E_PROCESSES: "1",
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
    listenFrom: rig.keeper,
    logDir,
    stacks: 1,
  });
}

/** Signs `person` in at the served address in `page`: the page's "Sign in with Google", which goes
 *  through the issuer's `/authorize`, where the issuer signs `person` in, and back to the served
 *  address's `/auth/callback`. An authorization the issuer refuses fails the sign-in with the
 *  issuer's own answer, and a callback that answers anything but its redirect fails it with the
 *  callback's. */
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
  // A redirect's body cannot be read; any other answer's body says why the sign-in stopped.
  const why = answer.status() === 302 ? "" : ` ${await answer.text()}`;
  expect(answer.status(), `/auth/callback for ${person} answered ${answer.status()}${why}`).toBe(
    302
  );
}

/** The paragraph of `editor` that holds the link at `origin`. */
function paragraphOf(editor: Locator, origin: string): Locator {
  return editor.locator("p").filter({ hasText: `${labels[origin]}:` });
}

/** Opens the document at the served address in `page`, once its editor shows every paragraph and
 *  its live room is connected through the front door. */
async function openDocument(page: Page, issueKey: string): Promise<Locator> {
  await page.goto(`${served}/issues/${issueKey}/spec`);
  const editor = documentEditor(page);
  for (const label of Object.values(labels)) await expect(editor).toContainText(label);
  await expect(connectedDot(page)).toHaveText("connected");
  return editor;
}

// A deployed run has no stack Postgres for a row to make its database on and start its servers
// against.
servedTest.skip(
  Boolean(process.env.PLAYWRIGHT_BASE_URL),
  "it starts servers of its own on this stack's Postgres, which a deployed run has none of"
);

// SLOW(>=2s): it starts a Dispatch server twice, the first on an empty database it migrates, and
// signs a person in through the dev OIDC issuer.
servedTest(
  "a link at a served or former address opens at the page's own origin, and is an ordinary link under a server that lists no former address",
  async ({ browser, rig }, testInfo) => {
    const stackDatabase = stackValue(process.env, "DATABASE_URL");
    if (stackDatabase === undefined) throw new Error("this stack names no DATABASE_URL");
    const name = `served_addresses_${randomUUID().replaceAll("-", "_")}`;
    const dbEnv = { ...process.env, DATABASE_URL: stackDatabase };
    const signingKey = randomBytes(32).toString("base64url");
    const servers: LaunchedStacks[] = [];
    const context = await browser.newContext({ ignoreHTTPSErrors: true });
    try {
      const database = await createStackDatabase(name, dbEnv);
      servers.push(
        await startServer(
          rig,
          database,
          signingKey,
          former,
          testInfo.outputPath("dispatch-with-former")
        )
      );
      const page = await context.newPage();
      await signIn(page, rig.issuer);
      // The document is written through the API, past the front door, as the agent session every
      // server of this harness takes; the project's default assignee is the person who signed in.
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
          paragraphOf(editor, origin).locator("a.dispatch-reference"),
          `the link at ${origin} is a reference to ${target.key}`
        ).toHaveAttribute("data-dispatch-href", `dispatch://${target.key}`);
      }
      const elsewhere = paragraphOf(editor, other);
      await expect(elsewhere.getByRole("link", { name: `${other}${path}` })).toHaveAttribute(
        "href",
        `${other}${path}`
      );
      await expect(elsewhere.locator("a.dispatch-reference")).toHaveCount(0);

      await paragraphOf(editor, former).locator("a.dispatch-reference").click();
      await expect(page).toHaveURL(`${served}${path}`);
      await expect(page.getByRole("heading", { name: target.title }).first()).toBeVisible();

      // The same web build, served by a server whose former list is empty: one session signs in at
      // both, since they share the database and the cookie key.
      await page.close();
      await servers[0].stop();
      servers.push(
        await startServer(
          rig,
          database,
          signingKey,
          undefined,
          testInfo.outputPath("dispatch-without-former")
        )
      );
      const reopened = await context.newPage();
      editor = await openDocument(reopened, document.key);
      await expect(
        paragraphOf(editor, canonical).locator("a.dispatch-reference"),
        `the link at ${canonical} is still a reference to ${target.key}`
      ).toHaveAttribute("data-dispatch-href", `dispatch://${target.key}`);
      const old = paragraphOf(editor, former);
      await expect(old.getByRole("link", { name: `${former}${path}` })).toHaveAttribute(
        "href",
        `${former}${path}`
      );
      await expect(old.locator("a.dispatch-reference")).toHaveCount(0);
    } finally {
      await context.close();
      for (const server of servers) await server.stop();
      await dropStackDatabase(name, dbEnv);
    }
  }
);
