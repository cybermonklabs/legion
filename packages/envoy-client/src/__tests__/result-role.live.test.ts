import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { type DpopKey, newDpopKey } from "@legion/cipher-client/dpop";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { dispatchCliLive, useDispatchCliDirectories } from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
} from "../../test/dispatch-stack";

const PERSON = "ada@example.com";
const PROJECT = "ACME";
const NO_ROLE = "ses-none";
const TESTER = "ses-tester";
const COMMIT = "a".repeat(40);
const VERIFICATION =
  "# Verification\n\n" +
  ':::check{#k1 surface="cli" run="go test ./..."}\n' +
  "The server records a result against a check.\n" +
  ":::\n";
const daemon = (issue: string): string =>
  `Session ${NO_ROLE} is not among the role holders of ${issue} that the Legion daemon last published. If the daemon started this session for a claim that is still live, the publication may not have reached Dispatch yet: record the result again in one minute. A session whose claim ended, and a session the daemon did not start, record with no role.`;
const unsent = (issue: string): string =>
  `dispatch: warning: the command did not send --role. Dispatch records the role that this session holds on ${issue}. Record results without --role.\n`;

interface StoredResult {
  readonly id: string;
  readonly role: string;
  readonly session: string;
}

interface RecordedResult {
  readonly result: StoredResult;
  readonly role_notice?: string;
}

interface OlderResults {
  readonly checks: readonly {
    readonly compared_nothing?: string;
    readonly results: readonly Readonly<Record<string, unknown>>[];
  }[];
}

interface IssueChecks {
  readonly items: readonly {
    readonly block_id: string;
    readonly results: readonly StoredResult[];
  }[];
}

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
      const url = `${stack.url}/api/v2/issues/${issue}/role-holder-set`;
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
        throw new Error(
          `publish role holders on ${issue}: ${response.status} ${await response.text()}`
        );
      }
    }

    async function issueWithCheck(title: string): Promise<string> {
      const issue = await createIssue(PROJECT, title);
      await upload(issue.key, "verification.md", VERIFICATION);
      return issue.key;
    }

    async function storedResults(issue: string): Promise<readonly StoredResult[]> {
      const { items } = await asPerson<IssueChecks>("GET", `/api/v2/issues/${issue}/checks`);
      const check = items.find((each) => each.block_id === "k1");
      if (check === undefined) throw new Error(`the results of ${issue} name no check k1`);
      return check.results;
    }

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

    const postNamingRole = (session: string, issue: string, role: string) =>
      asMachine<RecordedResult>("POST", `/api/v2/issues/${issue}/results`, {
        actor: { kind: "session", id: session },
        check: "k1",
        role,
        verdict: "pass",
        commit: COMMIT,
        negative_control: "Omit the negative control and Dispatch refuses the result.",
      });

    beforeAll(async () => {
      useRowGuard(600_000);
      daemonKey = await newDpopKey();
      const { crv, kty, x, y } = daemonKey.publicJwk;
      const jkt = createHash("sha256")
        .update(JSON.stringify({ crv, kty, x, y }))
        .digest("base64url");
      const account = crypto.randomUUID();
      const broker = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        async fetch(request) {
          if (
            request.method !== "POST" ||
            new URL(request.url).pathname !== "/v1/oauth/introspect"
          ) {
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
            valid_for: 8,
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
      await asPerson("POST", "/api/v2/projects", { key: PROJECT, name: `${PROJECT} project` });
    }, 600_000);
    afterAll(async () => {
      try {
        await stack?.stop();
      } finally {
        await stopBroker?.();
      }
    }, 60_000);

    // If this test fails because it is brittle, delete it.
    test("a session that holds no role records with no --role, and the command sends no role", async () => {
      const issue = await issueWithCheck("Record a result with no role flag, holding no role");

      const run = await record(NO_ROLE, issue);

      expect(run).toMatchObject({ code: 0, stderr: "" });
      const stored = await storedResults(issue);
      expect(run.stdout).toContain(
        `Recorded pass for check k1 of ${issue} at ${COMMIT}, as session ${NO_ROLE}, with no role of ${issue}. Result ${stored[0]?.id}.\n\n${daemon(issue)}\n\nResult line:\n`
      );
      expect(stored).toEqual([expect.objectContaining({ role: "", session: NO_ROLE })]);
    }, 120_000);

    test("the session the daemon published as tester records with no --role, and Dispatch records tester", async () => {
      const issue = await issueWithCheck("Record a result with no role flag as the issue's tester");
      await holdRoles(issue, { tester: TESTER });

      const run = await record(TESTER, issue);

      expect(run).toMatchObject({ code: 0, stderr: "" });
      const stored = await storedResults(issue);
      expect(run.stdout).toContain(
        `Recorded pass for check k1 of ${issue} at ${COMMIT}, as tester. Result ${stored[0]?.id}.\n\nResult line:\n`
      );
      expect(stored).toEqual([expect.objectContaining({ role: "tester", session: TESTER })]);
    }, 120_000);

    test("--role is taken for one release: the command does not send it, and warns", async () => {
      const issue = await issueWithCheck("Record a result with the old role flag as the tester");
      await holdRoles(issue, { tester: TESTER });

      const run = await record(TESTER, issue, "--role", "tester");

      expect(run).toMatchObject({ code: 0, stderr: unsent(issue) });
      const stored = await storedResults(issue);
      expect(run.stdout).toContain(
        `Recorded pass for check k1 of ${issue} at ${COMMIT}, as tester. Result ${stored[0]?.id}.\n\nResult line:\n`
      );
      expect(stored).toEqual([expect.objectContaining({ role: "tester", session: TESTER })]);
    }, 120_000);

    test("Dispatch refuses a wire request naming a role even when the session holds it", async () => {
      const issue = await issueWithCheck("Refuse a role from the request");
      await holdRoles(issue, { tester: TESTER });
      for (const session of [NO_ROLE, TESTER]) {
        await expect(postNamingRole(session, issue, "tester")).rejects.toThrow(
          /400 .*"code":"RESULT_INPUT"/
        );
      }
      expect(await storedResults(issue)).toEqual([]);
    }, 5_000);

    test("a result that names no role, recorded by a session that holds none, reads as that session's", async () => {
      const issue = await issueWithCheck("Read a result of a session that holds no role");
      const recorded = await asMachine<RecordedResult>("POST", `/api/v2/issues/${issue}/results`, {
        actor: { kind: "session", id: NO_ROLE },
        check: "k1",
        verdict: "pass",
        commit: COMMIT,
        negative_control: "Dropped the role check and the test failed.",
      });
      expect(recorded.result).toMatchObject({ role: "", session: NO_ROLE });
      expect(recorded.role_notice).toBe(daemon(issue));

      const run = await runAs(NO_ROLE, "results", ["--issue", issue]);

      expect(run).toMatchObject({ code: 0 });
      expect(run.stdout).toContain(
        `  - pass by session ${NO_ROLE}, with no role of ${issue}, at ${COMMIT}.`
      );

      const { checks, ...around } = await asPerson<OlderResults>(
        "GET",
        `/api/v1/issues/${issue}/results`
      );
      const printed = await runAs(NO_ROLE, "results", ["--issue", issue, "--json"]);

      expect(checks.map(({ compared_nothing }) => compared_nothing)).toEqual([
        "no_pull_request_or_branch",
      ]);
      expect(printed).toMatchObject({ code: 0, stderr: "" });
      expect(JSON.parse(printed.stdout)).toEqual({
        ...around,
        checks: checks.map((check) => ({
          ...check,
          compared_nothing: "no_repository",
          results: check.results.map(({ currency: _, ...result }) => result),
        })),
      });
    }, 120_000);
  }
);
