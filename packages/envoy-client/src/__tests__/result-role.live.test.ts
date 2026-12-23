import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { type DpopKey, newDpopKey } from "@legion/cipher-client/dpop";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

// The role a recorded result stores, over the whole path an agent records and reads it through:
// the real `dispatch` CLI, run as a child process against a real Dispatch server of this checkout,
// on a database of its own. Dispatch stores the role the recording session holds on the issue, as
// the Legion daemon last published it (PUT /api/v1/issues/{key}/role-holders), and never the role
// the request names. The server's own Go rows (result_role_test.go) prove the stored role and the
// answer's notice, and the CLI's unit rows prove the sentences it builds from an answer it is
// handed; neither proves that the answer the server sends is the answer the CLI reads and prints,
// which is what the rows below record a real result to find out.
//
// The command sends no role. It takes `--role` for one release, because the role prompts and
// skills that sessions already run tell them to pass it, and it warns that it did not send it. A
// later release of the server refuses a result that names a role, so each row that runs the CLI
// reads the server's own count of writes that named a role (envoy_dispatch_result_roles_named_total
// on /metrics) before and after the run, and wants it unchanged. The count is read only from its
// samples: before any row runs, `beforeAll` posts one record that names a role straight to the
// route and wants the count at 1, so a scrape with no sample is refused rather than read as 0, and
// a count that cannot see a named role fails there, whichever rows run.
//
// The controls: the command of the base commit refuses a record with no --role before it sends
// anything (exit 2, "recording a result needs role"), so the first two rows fail there; and it
// sends the role it is given, so the third row fails at the count, at the server's notice in what
// the command prints, and at the warning it does not print.

/** The person who owns the project and every document below, as the server's header identity
 *  names them. */
const PERSON = "ada@example.com";
/** The project whose issues each row makes one of its own in. */
const PROJECT = "ACME";
/** A session that holds no role of any issue below. */
const NO_ROLE = "ses-none";
/** The session a row publishes as its issue's tester. */
const TESTER = "ses-tester";
/** The commit every result below is recorded at. The project names no repository, so Dispatch
 *  stores a result at any commit. */
const COMMIT = "a".repeat(40);
/** The Verification document of every issue below: one check, k1, before the merge, which no CI
 *  run proves, so a session's result is what records it. */
const VERIFICATION =
  "# Verification\n\n" +
  ':::check{#k1 surface="cli" run="go test ./..."}\n' +
  "The server records a result against a check.\n" +
  ":::\n";
/** What the answer tells a session whose result Dispatch stored with no role, on a project that
 *  does not record proven sessions. */
const daemon = (issue: string): string =>
  `Session ${NO_ROLE} is not among the role holders of ${issue} that the Legion daemon last published. If the daemon started this session for a claim that is still live, the publication may not have reached Dispatch yet: record the result again in one minute. A session whose claim ended, and a session the daemon did not start, record with no role.`;
/** The one line the command writes to standard error for a call that gives `--role`. */
const unsent = (issue: string): string =>
  `dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on ${issue}. Record results without --role: a later release refuses it.\n`;
/** The server's count of result writes whose body named a role. */
const ROLES_NAMED = "envoy_dispatch_result_roles_named_total";

/** A result as the server stores it, the fields a row reads. */
interface StoredResult {
  readonly id: string;
  readonly role: string;
  readonly session: string;
}

/** A result's record as the route answers it, the fields a row reads. */
interface RecordedResult {
  readonly result: StoredResult;
  readonly role_notice?: string;
}

/** The checks of an issue with the results recorded against each, the fields a row reads. */
interface IssueResults {
  readonly checks: readonly {
    readonly block_id: string;
    readonly results: readonly StoredResult[];
  }[];
}

// Reserved here, at the file's module scope: the file's own `afterAll` removes the stack's
// directory and the state directory once the `describe` below has ended.
const directories = useDispatchCliDirectories();

describe.skipIf(!dispatchStackEnabled)(
  "the role of a recorded result over the real CLI against a real Dispatch",
  () => {
    let stack: DispatchStack | undefined;
    let daemonKey: DpopKey;
    let stopBroker: (() => Promise<void>) | undefined;
    const daemonToken = crypto.randomUUID();

    const { asPerson, asMachine, createIssue, upload, runAs } = dispatchCliLive({
      stack: () => stack,
      session: NO_ROLE,
      person: PERSON,
      spec: "# Design\n\nThe design, as it stands.\n",
      directories,
    });

    async function holdRoles(
      issue: string,
      holders: Readonly<Record<string, string>>
    ): Promise<void> {
      if (!stack) throw new Error("the Dispatch stack did not start");
      const url = `${stack.url}/api/v1/issues/${issue}/role-holders`;
      const response = await fetch(url, {
        method: "PUT",
        headers: {
          Authorization: `DPoP ${daemonToken}`,
          DPoP: await daemonKey.proof({ accessToken: daemonToken, method: "PUT", url }),
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          holders: Object.entries(holders).map(([role, session]) => ({ role, session })),
        }),
      });
      if (!response.ok) {
        throw new Error(`publish role holders on ${issue}: ${response.status} ${await response.text()}`);
      }
    }

    /** A new issue of the project with the Verification document above, and its key. */
    async function issueWithCheck(title: string): Promise<string> {
      const issue = await createIssue(PROJECT, title);
      await upload(issue.key, "verification.md", VERIFICATION);
      return issue.key;
    }

    /** Every result the server stores against check k1 of the issue, newest first. */
    async function storedResults(issue: string): Promise<readonly StoredResult[]> {
      const { checks } = await asPerson<IssueResults>("GET", `/api/v1/issues/${issue}/results`);
      const check = checks.find((each) => each.block_id === "k1");
      if (check === undefined) throw new Error(`the results of ${issue} name no check k1`);
      return check.results;
    }

    /** The server's count of result writes whose body named a role, summed over its samples. A
     *  scrape with no sample of the counter is refused: it would read as 0 named. */
    async function rolesNamed(): Promise<number> {
      if (stack === undefined) throw new Error("the Dispatch stack did not start");
      const response = await fetch(`${stack.url}/metrics`);
      const text = await response.text();
      if (!response.ok) throw new Error(`GET /metrics: ${response.status} ${text}`);
      const samples = text
        .split("\n")
        .filter((line) => line.startsWith(`${ROLES_NAMED}{`))
        .map((line) => Number(line.slice(line.lastIndexOf(" ") + 1)));
      if (samples.length === 0 || !samples.every(Number.isFinite)) {
        throw new Error(`GET /metrics holds no readable sample of ${ROLES_NAMED}: ${text}`);
      }
      return samples.reduce((total, sample) => total + sample, 0);
    }

    /** `dispatch result` of check k1 of the issue at COMMIT, run as the session, with `flags`. */
    const record = (session: string, issue: string, ...flags: string[]) =>
      runAs(session, "result", [
        "--issue",
        issue,
        "--check",
        "k1",
        ...flags,
        "--verdict",
        "pass",
        "--commit",
        COMMIT,
        "--negative-control",
        "Dropped the role check and the test failed.",
      ]);

    /** A record of check k1 of the issue at COMMIT posted straight to the route as the session,
     *  with the role named in its body. */
    const postNamingRole = (session: string, issue: string, role: string) =>
      asMachine<RecordedResult>("POST", `/api/v1/issues/${issue}/results`, {
        actor: { kind: "session", id: session },
        check: "k1",
        role,
        verdict: "pass",
        commit: COMMIT,
        negative_control: "Omit the negative control and Dispatch refuses the result.",
      });

    beforeAll(async () => {
      daemonKey = await newDpopKey();
      const { crv, kty, x, y } = daemonKey.publicJwk;
      const jkt = createHash("sha256").update(JSON.stringify({ crv, kty, x, y })).digest("base64url");
      const account = crypto.randomUUID();
      const broker = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        async fetch(request) {
          if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/oauth/introspect") {
            return new Response(null, { status: 404 });
          }
          if (request.headers.get("Authorization") !== `Bearer ${account}`) {
            return new Response(null, { status: 401 });
          }
          if (new URLSearchParams(await request.text()).get("token") !== daemonToken) {
            return Response.json({ active: false });
          }
          return Response.json({
            active: true,
            client_id: "dispatch-token-exchange",
            exp: Math.floor(Date.now() / 1000) + 3600,
            jkt,
            person: PERSON,
            project_scope: "named",
            projects: [PROJECT],
            scope: "legion-status",
            session: `legion-daemon:${PROJECT}`,
          });
        },
      });
      stopBroker = () => broker.stop(true);
      const accountFile = join(directories.state, "broker-account");
      await writeFile(accountFile, account, { mode: 0o600 });
      stack = await startDispatchStack({
        work: directories.stack,
        env: {
          DISPATCH_AGENT_SECRETS_URL: broker.url.href,
          DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE: accountFile,
        },
      });
      await asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
      // The count's control: one write that names a role, so the count has a sample to read and
      // is shown to see a named role before any row reads it.
      await postNamingRole(NO_ROLE, await issueWithCheck("The count's control"), "tester");
      const named = await rolesNamed();
      if (named !== 1) throw new Error(`one write named a role, and the count reads ${named}`);
    }, 600_000);
    afterAll(async () => {
      try {
        await stack?.stop();
      } finally {
        await stopBroker?.();
      }
    }, 60_000);

    test("a session that holds no role records with no --role, and the command sends no role", async () => {
      const issue = await issueWithCheck("Record a result with no role flag, holding no role");
      const named = await rolesNamed();

      const run = await record(NO_ROLE, issue);

      expect(run).toMatchObject({ code: 0, stderr: "" });
      const stored = await storedResults(issue);
      expect(run.stdout).toContain(
        `Recorded pass for check k1 of ${issue} at ${COMMIT}, as session ${NO_ROLE}, with no role of ${issue}. Result ${stored[0]?.id}.\n\n${daemon(issue)}\n\nResult line:\n`
      );
      expect(await rolesNamed()).toBe(named);
      expect(stored).toEqual([expect.objectContaining({ role: "", session: NO_ROLE })]);
    }, 120_000);

    test("the session the daemon published as tester records with no --role, and Dispatch records tester", async () => {
      const issue = await issueWithCheck("Record a result with no role flag as the issue's tester");
      await holdRoles(issue, { tester: TESTER });
      const named = await rolesNamed();

      const run = await record(TESTER, issue);

      expect(run).toMatchObject({ code: 0, stderr: "" });
      const stored = await storedResults(issue);
      expect(run.stdout).toContain(
        `Recorded pass for check k1 of ${issue} at ${COMMIT}, as tester. Result ${stored[0]?.id}.\n\nResult line:\n`
      );
      expect(await rolesNamed()).toBe(named);
      expect(stored).toEqual([expect.objectContaining({ role: "tester", session: TESTER })]);
    }, 120_000);

    test("--role is taken for one release: the command does not send it, and warns", async () => {
      const issue = await issueWithCheck("Record a result with the old role flag as the tester");
      await holdRoles(issue, { tester: TESTER });
      const named = await rolesNamed();

      const run = await record(TESTER, issue, "--role", "tester");

      expect(run).toMatchObject({ code: 0, stderr: unsent(issue) });
      const stored = await storedResults(issue);
      expect(run.stdout).toContain(
        `Recorded pass for check k1 of ${issue} at ${COMMIT}, as tester. Result ${stored[0]?.id}.\n\nResult line:\n`
      );
      expect(await rolesNamed()).toBe(named);
      expect(stored).toEqual([expect.objectContaining({ role: "tester", session: TESTER })]);
    }, 120_000);

    test("a result that names no role, recorded by a session that holds none, reads as that session's", async () => {
      const issue = await issueWithCheck("Read a result of a session that holds no role");
      const recorded = await asMachine<RecordedResult>("POST", `/api/v1/issues/${issue}/results`, {
        actor: { kind: "session", id: NO_ROLE },
        check: "k1",
        verdict: "pass",
        commit: COMMIT,
        negative_control: "Dropped the role check and the test failed.",
      });
      expect(recorded.result).toMatchObject({ role: "", session: NO_ROLE });
      // A call that names no role is told why the session has none, and nothing of a named role.
      expect(recorded.role_notice).toBe(daemon(issue));
      expect(recorded).not.toHaveProperty("role_not_taken");

      const run = await runAs(NO_ROLE, "results", ["--issue", issue]);

      expect(run).toMatchObject({ code: 0 });
      expect(run.stdout).toContain(
        `  - pass by session ${NO_ROLE}, with no role of ${issue}, at ${COMMIT}.`
      );
    }, 120_000);
  }
);
