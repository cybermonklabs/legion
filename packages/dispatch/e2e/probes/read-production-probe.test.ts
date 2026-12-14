import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { mkdir, readFile, stat, symlink, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";
import { type Browser, chromium } from "@playwright/test";
import type { Harness } from "../harness-start";

const root = resolve(import.meta.dir, "../../../..");
const probe = join(root, "scripts/dispatch/read-production-probe.sh");
const temporary = temporaryDirectories("read-probe");
const digest = (bytes: string | Uint8Array) => createHash("sha256").update(bytes).digest("hex");

async function run(command: string[], cwd: string, env: Record<string, string | undefined>) {
  const child = Bun.spawn(command, { cwd, env, stdin: "ignore", stdout: "pipe", stderr: "pipe" });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

// A missing build or browser must fail this manual test, not remove its only row from discovery.
test("owned baseline refuses proof and locally served head passes the read probe", async () => {
  const directory = temporary();
  const headBuild = process.env.READ_PRODUCTION_HEAD_BUILD;
  const baseBuild = process.env.READ_PRODUCTION_BASE_BUILD;
  const evidenceRoot = process.env.EVIDENCE_DIR;
  const provider = process.env.DISPATCH_E2E_PG_BIN;
  const browserPath = process.env.PLAYWRIGHT_BROWSERS_PATH;
  if (!headBuild || !baseBuild || !provider || !browserPath || !evidenceRoot) {
    throw new Error(
      "Set READ_PRODUCTION_HEAD_BUILD, READ_PRODUCTION_BASE_BUILD, DISPATCH_E2E_PG_BIN, PLAYWRIGHT_BROWSERS_PATH and EVIDENCE_DIR"
    );
  }
  const headSHA = (await readFile(join(headBuild, "COMMIT"), "utf8")).trim();
  const baseSHA = (await readFile(join(baseBuild, "COMMIT"), "utf8")).trim();
  expect(headSHA).toMatch(/^[0-9a-f]{40}$/);
  expect(baseSHA).toMatch(/^[0-9a-f]{40}$/);
  expect(baseSHA).not.toBe(headSHA);
  const env = {
    PATH: process.env.PATH,
    TMPDIR: directory,
    BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    ...versionControlEnvironment(join(directory, "home")),
  };
  const git = await gitBinary(directory);
  const bin = join(directory, "bin");
  await mkdir(bin);
  await symlink(git, join(bin, "git"));
  env.PATH = `${bin}:${env.PATH}`;
  const ancestor = await run(["git", "merge-base", "--is-ancestor", baseSHA, headSHA], root, env);
  expect(
    ancestor.code,
    "The negative control must be an immutable ancestor of the head build"
  ).toBe(0);
  const cleared = Object.keys(process.env).filter((key) =>
    /^(DISPATCH_|E2E_|FAKE_|PLAYWRIGHT_|DATABASE_URL$|PGHOSTADDR$)/.test(key)
  );
  const restore = captureEnvironment([
    ...cleared,
    "TMPDIR",
    "DISPATCH_E2E_REAL_BROKER",
    "DISPATCH_E2E_SERVER_BIN",
    "DISPATCH_E2E_SERVER_WEB_DIST",
  ]);
  let baseline: Harness | undefined;
  let stopStacks: ((keep: boolean) => Promise<void>) | undefined;
  let resetSession: (() => void) | undefined;
  let browser: Browser | undefined;
  try {
    for (const key of cleared) delete process.env[key];
    process.env.TMPDIR = directory;
    process.env.DISPATCH_E2E_PG_BIN = provider;
    process.env.PLAYWRIGHT_BROWSERS_PATH = browserPath;
    process.env.DISPATCH_E2E_REAL_BROKER = "0";
    process.env.DISPATCH_E2E_SERVER_BIN = join(headBuild, "envoy-dispatch");
    process.env.DISPATCH_E2E_SERVER_WEB_DIST = join(headBuild, "web");
    // Harness modules capture their mode and ports at import, after this row owns them.
    const pool = await import("../harness-pool");
    stopStacks = pool.stopStacks;
    const [stack] = await pool.startStacks(1);
    const { startHarness } = await import("../harness-start");
    const control = await startHarness({
      env: {
        DATABASE_URL: stack.env.DATABASE_URL,
        DISPATCH_E2E_SERVER_BIN: join(baseBuild, "envoy-dispatch"),
        DISPATCH_E2E_SERVER_WEB_DIST: join(baseBuild, "web"),
      },
    });
    baseline = control;
    const restorePorts = captureEnvironment(Object.keys(stack.env));
    try {
      for (const [key, value] of Object.entries(stack.env)) process.env[key] = value;
      const api = await import("../api");
      const { resetDatabase } = await import("../seed");
      const psql = await import("../psql");
      resetSession = psql.resetSession;
      await resetDatabase();
      await api.createProject({ key: "INFRA", name: "Owned read probe fixtures" });
      await psql.sql("update projects set next_number = 1098 where key = 'INFRA'");
      const first = await api.createIssue({
        project: "INFRA",
        title: "First owned read probe fixture",
        spec: ":::requirement{#r-one}\nCurrent first requirement\n:::\n",
      });
      const second = await api.createIssue({
        project: "INFRA",
        title: "Second owned read probe fixture",
        spec: ":::requirement{#r-two}\nCurrent second requirement\n:::\n\n:::decision{#choice}\nKeep the exact words\n\nThe read uses the original decision.\n:::\n",
      });
      expect(first.key).toBe("INFRA-1098");
      const comment = await api.createComment(second.key, { body: "Visible comment" });
      const old = Buffer.from("# Stored café\n\nAn exact old version.\n");
      await writeFile(join(directory, "old.md"), old);
      const manifest = {
        reader: "alice",
        browser_storage_state: "browser.json",
        issues: [
          {
            key: first.key,
            converted: false,
            samples: [{ kind: "block", id: "", ref: "", words: "Current first requirement" }],
          },
          {
            key: second.key,
            converted: false,
            samples: [{ kind: "block", id: "", ref: "", words: "Current second requirement" }],
          },
        ],
        comment: { issue: second.key, id: comment.id, words: "Visible comment" },
        decision: {
          issue: second.key,
          kind: "block",
          id: "",
          ref: "",
          words: "Keep the exact words",
        },
        old_version: {
          issue: first.key,
          role: "spec",
          version: 183,
          file: "old.md",
          sha256: digest(old),
        },
      };
      const fixturePath = join(directory, "fixtures.json");
      expect(first.primary_artifact_id).toMatch(/^[0-9a-f-]{36}$/);
      await psql.sql(`insert into artifact_versions (artifact_id, number, markdown, size, sha256, authors, named, summary)
        values ('${first.primary_artifact_id}'::uuid, 183, $probe$${old.toString("utf8")}$probe$,
          ${old.length}, '${digest(old)}', '[]', false, 'Owned historical byte fixture')`);
      await psql.sql(`insert into artifact_versions (artifact_id, number, markdown, size, sha256, authors, named, summary)
        select artifact_id, 184, markdown, size, sha256, authors, false, 'Current owned fixture'
        from artifact_versions where artifact_id = '${first.primary_artifact_id}'::uuid and number = 1`);
      const headURL = `http://127.0.0.1:${stack.env.DISPATCH_E2E_PORT}`;
      const baseURL = `http://127.0.0.1:${control.env.DISPATCH_E2E_PORT}`;
      const token = await api.mintAgentToken("Owned read probe", "alice");
      const fixtureGet = async (path: string) => {
        const response = await fetch(headURL + path, {
          headers: { Authorization: `Bearer ${token}` },
        });
        expect(response.status).toBe(200);
        return await response.json();
      };
      expect((await fixtureGet("/healthz")).commit).toBe(headSHA);
      const baselineHealth = await fetch(baseURL + "/healthz");
      expect((await baselineHealth.json()).commit).toBe(baseSHA);
      for (const issue of manifest.issues) {
        const tree = await fixtureGet(`/api/v1/issues/${issue.key}/tree`);
        for (const sample of issue.samples) {
          const node = tree.nodes.find(
            (one: { text: string; role: string }) =>
              one.role !== "context" && one.text.includes(sample.words)
          );
          expect(node).toBeDefined();
          sample.id = node.id;
          sample.ref = `dispatch://${issue.key}/spec#b-${node.block_id}`;
        }
        if (issue.key === second.key) {
          const node = tree.nodes.find(
            (one: { supertag: string; text: string }) =>
              one.supertag === "decision" && one.text.includes(manifest.decision.words)
          );
          expect(node).toBeDefined();
          manifest.decision.id = node.id;
          manifest.decision.ref = `dispatch://${issue.key}/spec#b-${node.block_id}`;
        }
      }
      await writeFile(fixturePath, JSON.stringify(manifest));
      browser = await chromium.launch();
      const signedIn = await browser.newContext({ baseURL: headURL });
      try {
        const { signIn } = await import("../users");
        await signIn(signedIn, "alice");
        await signedIn.storageState({ path: join(directory, "browser.json") });
      } finally {
        await signedIn.close();
      }
      await browser.close();
      browser = undefined;
      await api.quiesceDocuments();
      const snapshot = async () =>
        await psql.sql(`select jsonb_build_object(
        'issues', (select jsonb_agg(jsonb_build_array(key,title,status) order by key) from issues where key in ('INFRA-1098','${second.key}')),
        'versions', (select jsonb_agg(jsonb_build_array(v.id,v.number,v.markdown) order by v.id) from artifact_versions v join artifacts a on a.id=v.artifact_id where a.issue_key in ('INFRA-1098','${second.key}')),
        'issue_read_marks', (select jsonb_agg(to_jsonb(s) order by s.login,s.issue_key) from user_issue_state s),
        'document_read_marks', (select jsonb_agg(to_jsonb(s) order by s.login,s.artifact_id) from user_document_reads s),
        'comments', (select jsonb_agg(jsonb_build_array(id,body,edited_at,deleted_at) order by id) from comments where issue_key in ('INFRA-1098','${second.key}')))::text`);
      const before = await snapshot();
      const childEnv = { ...env, DISPATCH_TOKEN: token, PLAYWRIGHT_BROWSERS_PATH: browserPath };
      const browserStateSHA256 = digest(await readFile(join(directory, "browser.json")));
      const execute = async (name: string, target: string, expected: number) => {
        const evidence = join(resolve(evidenceRoot), name);
        const answer = await run(
          [
            "bash",
            probe,
            "--url",
            target,
            "--merge",
            headSHA,
            "--fixtures",
            fixturePath,
            "--evidence",
            evidence,
          ],
          root,
          childEnv
        );
        expect(answer.code, `${name}: ${answer.stdout}\n${answer.stderr}`).toBe(expected);
        const report = JSON.parse(await readFile(join(evidence, "result.json"), "utf8"));
        expect(report.exit).toBe(expected);
        expect(report.probe_sha256).toBe(digest(await readFile(probe)));
        expect((await stat(evidence)).mode & 0o777).toBe(0o700);
        return { evidence, report };
      };
      const negative = await execute("baseline-negative-control", baseURL, 3);
      expect(negative.report.stage).toBe("deployed-commit");
      expect(negative.report.production_proof).toBe(false);
      const negativeRequests = (await readFile(join(negative.evidence, "requests.jsonl"), "utf8"))
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(negativeRequests.map((request) => request.path)).toEqual(["/healthz"]);
      const passing = await execute("head", headURL, 0);
      expect(passing.report.production_proof).toBe(true);
      expect(passing.report.owner_modes).toEqual([
        { issue: first.key, converted: false },
        { issue: second.key, converted: false },
      ]);
      for (const issue of manifest.issues) {
        for (const role of ["spec", "verification", "plan"]) {
          expect(passing.report.assertions).toContainEqual({
            assertion: `${issue.key}:${role}-id`,
            passed: true,
          });
        }
      }
      expect(
        passing.report.assertions.some(
          (assertion: { assertion: string; passed: boolean }) =>
            assertion.assertion === "byte-exact-old-version" && assertion.passed
        )
      ).toBe(true);
      expect(await snapshot(), "The read-only probe changed fixture content").toBe(before);
      expect(digest(await readFile(join(directory, "browser.json")))).toBe(browserStateSHA256);
      const traffic = JSON.parse(
        await readFile(join(passing.evidence, "browser-requests.json"), "utf8")
      );
      expect(
        traffic
          .filter((request: { allowed?: boolean }) => request.allowed === true)
          .every((request: { method: string }) => request.method === "GET")
      ).toBe(true);
      expect(
        traffic.some(
          (request: { method: string; allowed?: boolean }) =>
            request.method === "WEBSOCKET" && request.allowed === false
        )
      ).toBe(true);
      manifest.reader = "bob";
      await writeFile(fixturePath, JSON.stringify(manifest));
      const otherReader = await execute("different-reader", headURL, 2);
      expect(otherReader.report.stage).toBe("reader-identity");
      expect(otherReader.report.production_proof).toBe(false);
      manifest.reader = "alice";
      const emptyState = join(directory, "empty-browser.json");
      await writeFile(emptyState, JSON.stringify({ cookies: [], origins: [] }));
      manifest.browser_storage_state = "empty-browser.json";
      await writeFile(fixturePath, JSON.stringify(manifest));
      const missingSignIn = await execute("missing-browser-sign-in", headURL, 2);
      expect(missingSignIn.report.stage).toBe("browser-sign-in");
      expect(missingSignIn.report.production_proof).toBe(false);
      expect(digest(await readFile(join(directory, "browser.json")))).toBe(browserStateSHA256);
      console.log("owned baseline: exit=3 at deployed-commit; no issue/page reads");
      console.log(
        "owned head: exit=0; browser/tree/comments/decisions/old bytes agree; fixture content unchanged"
      );
      console.log("missing browser sign-in: exit=2; existing storageState unchanged");
      console.log("different reader: exit=2; no browser page or visibility substitution");
    } finally {
      restorePorts();
    }
  } finally {
    try {
      await browser?.close();
    } finally {
      resetSession?.();
      try {
        await baseline?.stop();
      } finally {
        try {
          await stopStacks?.(true);
        } finally {
          restore();
        }
      }
    }
  }
});
