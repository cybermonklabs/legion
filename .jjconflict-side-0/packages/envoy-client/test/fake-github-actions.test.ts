import { describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import {
  githubTokenMetadata,
  type MetadataRead,
  readMetadata,
  startFakeGitHubActions,
} from "./fake-github-actions";

const REPOSITORY = "example-org/probe";
const A = "a1".repeat(20);
const B = "b2".repeat(20);

async function installationToken(base: string): Promise<string> {
  const installation = await fetch(`${base}/repos/${REPOSITORY}/installation`);
  expect(installation.status).toBe(200);
  expect(await installation.json()).toMatchObject({ id: 7 });
  const response = await fetch(`${base}/app/installations/7/access_tokens`, { method: "POST" });
  expect(response.status).toBe(201);
  const answer = (await response.json()) as { token: string };
  return answer.token;
}

describe("GitHub result metadata adapter", () => {
  test.each(["http://127.0.0.1:1", "http://[::1]:1"])(
    "accepts the loopback IP metadata URL %s without making a request",
    (api) => {
      expect(() => githubTokenMetadata("", api)).not.toThrow();
    }
  );

  test.each(["http://127.example.test", "http://localhost", "http://10.0.0.1"])(
    "refuses the non-loopback-IP metadata URL %s before making a request",
    (api) => {
      expect(() => githubTokenMetadata("", api)).toThrow(
        "the GitHub API URL must be HTTPS, or loopback HTTP, without credentials or query"
      );
    }
  );

  test("API-only metadata smoke forwards the actual HTTP reads and never serves an issuer", async () => {
    const githubToken = fixtureSecret("github");
    const content = "name: probe\njobs:\n  reconcile:\n    runs-on: ubuntu-latest\n";
    const compare = `/repos/${REPOSITORY}/compare/${B}...${A}?per_page=1&page=2`;
    const tree = `/repos/${REPOSITORY}/git/trees/${A}%3A.dispatch%2Fspec`;
    const blob = `/repos/${REPOSITORY}/git/blobs/${"c3".repeat(20)}`;
    const file = `/repos/${REPOSITORY}/contents/.github/workflows/probe.yaml?ref=${B}`;
    const check = {
      id: 42,
      name: "reconcile",
      head_sha: B,
      status: "in_progress",
      app: { slug: "github-actions" },
    };
    const answers = new Map<string, unknown>([
      [`/repos/${REPOSITORY}`, { default_branch: "main", ignored_secret: githubToken }],
      [
        compare,
        {
          status: "behind",
          ahead_by: 0,
          behind_by: 2,
          total_commits: 0,
          base_commit: { sha: B },
          merge_base_commit: { sha: A },
        },
      ],
      [`/repos/${REPOSITORY}/check-runs/42`, check],
      [
        tree,
        {
          sha: "d4".repeat(20),
          truncated: false,
          tree: [
            {
              path: "probe.yaml",
              type: "blob",
              mode: "100644",
              sha: "c3".repeat(20),
              size: content.length,
            },
          ],
        },
      ],
      [
        blob,
        {
          sha: "c3".repeat(20),
          size: content.length,
          encoding: "base64",
          content: Buffer.from(content).toString("base64"),
        },
      ],
      [
        file,
        {
          type: "file",
          sha: "e5".repeat(20),
          size: content.length,
          encoding: "base64",
          content: Buffer.from(content).toString("base64"),
        },
      ],
    ]);
    const asked: { route: string; authorization: string | null; accept: string | null }[] = [];
    const upstream = Bun.serve({
      hostname: loopbackHost(),
      port: 0,
      fetch(request) {
        const url = new URL(request.url);
        const route = `${url.pathname}${url.search}`;
        asked.push({
          route,
          authorization: request.headers.get("Authorization"),
          accept: request.headers.get("Accept"),
        });
        const answer = answers.get(route);
        return answer === undefined
          ? Response.json({ message: "Not Found" }, { status: 404 })
          : Response.json(answer);
      },
    });
    const adapter = startFakeGitHubActions({
      installations: { [REPOSITORY]: 7 },
      metadata: githubTokenMetadata(githubToken, upstream.url.href),
    });
    try {
      expect((await fetch(`${adapter.url}/repos/${REPOSITORY}`)).status).toBe(401);
      const token = await installationToken(adapter.url);
      for (const [route, answer] of answers) {
        const response = await fetch(`${adapter.url}${route}`, {
          headers: {
            Authorization: `Bearer ${token}`,
            Accept: "application/vnd.github.object+json",
          },
        });
        expect(response.status).toBe(200);
        expect(await response.json()).toEqual(answer);
      }
      expect(asked.map((request) => request.route)).toEqual([...answers.keys()]);
      expect(asked.every((request) => request.authorization === `Bearer ${githubToken}`)).toBe(
        true
      );
      expect(
        asked.every((request) => request.accept === "application/vnd.github.object+json")
      ).toBe(true);
      for (const route of [
        "/.well-known/openid-configuration",
        "/keys",
        "/_actions/token?audience=proof",
      ]) {
        expect((await fetch(`${adapter.url}${route}`)).status).toBe(404);
      }
      expect(() =>
        adapter.addRun({
          repository: REPOSITORY,
          workflow: ".github/workflows/probe.yaml",
          ref: "refs/heads/main",
          sha: B,
          runId: 1,
          runAttempt: 1,
          checkRunId: 42,
          checkRunName: "reconcile",
        })
      ).toThrow("cannot mint Actions tokens");
      expect(() => adapter.setFile(REPOSITORY, A, "probe.yaml", content)).toThrow(
        "cannot set fixture files"
      );
      expect(() => adapter.setFiles(REPOSITORY, A, ".dispatch/spec", {})).toThrow(
        "API-only metadata cannot set fixture files"
      );
      expect(() => adapter.setDefaultBranch(REPOSITORY, "main")).toThrow(
        "API-only metadata cannot set a fixture branch"
      );
      expect(() => adapter.setCompare(REPOSITORY, B, A, "behind")).toThrow(
        "API-only metadata cannot set a fixture compare"
      );
      const served = adapter.reads.filter((read) => read.source === "GITHUB_TOKEN");
      expect(served.map((read) => read.route)).toEqual([...answers.keys()]);
      expect(served.find((read) => read.route === compare)?.answer).toMatchObject({
        status: "behind",
        base_sha: B,
        merge_base_sha: A,
      });
      expect(served.find((read) => read.route === file)?.answer).toMatchObject({
        content_sha256: createHash("sha256").update(content).digest("hex"),
        decoded_bytes: content.length,
      });
      const receipt = JSON.stringify(adapter.reads);
      expect(receipt).not.toContain(githubToken);
      expect(receipt).not.toContain(token);
      expect(receipt).not.toContain(Buffer.from(content).toString("base64"));
      expect(receipt).not.toContain("Authorization");
    } finally {
      await adapter.stop();
      await upstream.stop(true);
    }
  });

  test("the mismatch fixture changes only one genuine check-run head", async () => {
    const original = {
      id: 42,
      name: "reconcile",
      head_sha: B,
      status: "in_progress",
      app: { slug: "github-actions" },
    };
    const adapter = startFakeGitHubActions({
      installations: { [REPOSITORY]: 7 },
      metadata: async () => ({ status: 200, answer: original, source: "GITHUB_TOKEN" }),
      checkRunHead: { id: "42", sha: A },
    });
    try {
      const token = await installationToken(adapter.url);
      const response = await fetch(`${adapter.url}/repos/${REPOSITORY}/check-runs/42`, {
        headers: { Authorization: `Bearer ${token}` },
      });
      expect(await response.json()).toEqual({ ...original, head_sha: A });
      expect(adapter.reads.at(-1)).toMatchObject({
        original_head_sha: B,
        fixture_override: "check-run-head",
        source: "GITHUB_TOKEN",
        answer: { id: 42, name: "reconcile", head_sha: A },
      });
      const untouched = await fetch(`${adapter.url}/repos/${REPOSITORY}/check-runs/43`, {
        headers: { Authorization: `Bearer ${token}` },
      });
      expect(await untouched.json()).toEqual(original);
      expect(adapter.reads.at(-1)).not.toHaveProperty("fixture_override");
    } finally {
      await adapter.stop();
    }
  });

  test("a malformed overridden check run records exactly one failed metadata read", async () => {
    const adapter = startFakeGitHubActions({
      installations: { [REPOSITORY]: 7 },
      metadata: async () => ({
        status: 200,
        answer: { head_sha: "not-a-commit" },
        source: "GITHUB_TOKEN",
      }),
      checkRunHead: { id: "42", sha: A },
    });
    try {
      const token = await installationToken(adapter.url);
      const before = adapter.reads.length;
      const route = `/repos/${REPOSITORY}/check-runs/42`;
      const response = await fetch(`${adapter.url}${route}`, {
        headers: { Authorization: `Bearer ${token}` },
      });
      expect(response.status).toBe(502);
      expect(await response.json()).toEqual({ message: "Metadata source failed" });
      expect(adapter.reads.slice(before)).toEqual([
        {
          method: "GET",
          route,
          status: 502,
          source: "GITHUB_TOKEN",
          answer: { answered: false },
        },
      ]);
    } finally {
      await adapter.stop();
    }
  });

  test("upstream refusal and transport failure are recorded once without credentials", async () => {
    const credential = fixtureSecret("github");
    const reads: MetadataRead[] = [];
    let calls = 0;
    const refused = await readMetadata(
      async () => {
        calls += 1;
        return { status: 503, answer: { message: credential }, source: "GITHUB_TOKEN" };
      },
      reads,
      `/repos/${REPOSITORY}`
    );
    expect(refused.status).toBe(503);
    await expect(
      readMetadata(
        async () => {
          calls += 1;
          throw new Error(credential);
        },
        reads,
        `/repos/${REPOSITORY}`
      )
    ).rejects.toThrow("the GitHub metadata read failed");
    expect(calls).toBe(2);
    expect(reads.map((read) => read.status)).toEqual([503, 502]);
    expect(JSON.stringify(reads)).not.toContain(credential);
  });

  test("broker fixtures keep token issuance and add explicit comparison orientation", async () => {
    const adapter = startFakeGitHubActions({ installations: { [REPOSITORY]: 7 } });
    try {
      adapter.setDefaultBranch(REPOSITORY, "main");
      adapter.setCompare(REPOSITORY, B, A, "behind");
      adapter.setCompare(REPOSITORY, A, B, "ahead");
      const request = adapter.addRun({
        repository: REPOSITORY,
        workflow: ".github/workflows/probe.yaml",
        ref: "refs/heads/topic/probe",
        sha: B,
        runId: 1,
        runAttempt: 1,
        checkRunId: 42,
        checkRunName: "reconcile",
      });
      const response = await fetch(`${request.requestUrl}&audience=proof`, {
        headers: { Authorization: `Bearer ${request.requestToken}` },
      });
      const answer = (await response.json()) as { value: string };
      const claims = JSON.parse(
        Buffer.from(answer.value.split(".")[1] ?? "", "base64url").toString("utf8")
      );
      expect(claims).toMatchObject({
        event_name: "push",
        sha: B,
        check_run_id: "42",
        aud: "proof",
      });
      expect((await fetch(`${adapter.url}/.well-known/openid-configuration`)).status).toBe(200);
      const token = await installationToken(adapter.url);
      const headers = { Authorization: `Bearer ${token}` };
      expect(await (await fetch(`${adapter.url}/repos/${REPOSITORY}`, { headers })).json()).toEqual(
        { default_branch: "main" }
      );
      expect(
        await (
          await fetch(`${adapter.url}/repos/${REPOSITORY}/compare/${B}...${A}?per_page=1&page=2`, {
            headers,
          })
        ).json()
      ).toEqual({ status: "behind" });
      expect(
        await (
          await fetch(`${adapter.url}/repos/${REPOSITORY}/compare/${A}...${B}?per_page=1&page=2`, {
            headers,
          })
        ).json()
      ).toEqual({ status: "ahead" });
      expect(adapter.reads).toEqual([]);
    } finally {
      await adapter.stop();
    }
  });
});
