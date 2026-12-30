import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { dispatchCliEnvironment } from "./dispatch-child-environment";
import { startDispatchStack } from "./dispatch-stack";

const previous = process.env.ASK_ROLLOUT_PREVIOUS;
const previousSHA = process.env.ASK_ROLLOUT_PREVIOUS_SHA;
const candidateSHA = process.env.ASK_ROLLOUT_CANDIDATE_SHA;
assert.ok(
  previous && previousSHA && candidateSHA,
  "set the previous checkout and both expected revisions"
);
function revision(cwd: string): string {
  const result = Bun.spawnSync(["git", "rev-parse", "HEAD"], { cwd });
  assert.equal(result.exitCode, 0, result.stderr.toString());
  return result.stdout.toString().trim();
}
const candidate = resolve(import.meta.dir, "../../..");
assert.equal(revision(previous), previousSHA);
assert.equal(revision(candidate), candidateSHA);
assert.notEqual(candidateSHA, previousSHA);
const work = await mkdtemp(join(tmpdir(), "ask-ref-rollout-"));
process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + 720_000);
const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
  "base64"
);
const beforeWording = "Which buoy marks the eastern inlet?";
const afterWording = "Which buoy marks the eastern inlet after dark?";
const failures: string[] = [];
let count = 0;

try {
  for (const server of ["previous", "candidate"] as const) {
    const previousServer = server === "previous";
    const stack = await startDispatchStack({
      work: join(work, server),
      checkout: previousServer ? previous : candidate,
    });
    try {
      assert.match(stack.url, /^http:\/\/127\.0\.0\.1:\d+$/);
      const [database] = await stack.readDatabase((sql) => sql`select current_database() as name`);
      assert.match(database.name, /^dispatch_stack/);
      console.log(
        "STACK",
        JSON.stringify({
          server,
          checkout: previousServer ? previousSHA : candidateSHA,
          database: database.name,
        })
      );
      async function api(method: string, route: string, data?: unknown) {
        const reply = await fetch(stack.url + route, {
          method,
          headers: { "Content-Type": "application/json", "X-Dispatch-User": "rollout@example.com" },
          body: data === undefined ? undefined : JSON.stringify(data),
          signal: AbortSignal.timeout(15_000),
        });
        const text = await reply.text();
        assert.ok(reply.ok, `${method} ${route}: ${reply.status} ${text}`);
        return JSON.parse(text);
      }
      const env = dispatchCliEnvironment({
        path: process.env.PATH,
        state: join(work, server, "cli"),
        session: "session-ask-rollout",
        url: stack.url,
        token: stack.token,
      });
      async function cli(root: string, ...args: string[]) {
        const child = Bun.spawn(
          [process.execPath, join(root, "packages/envoy-client/bin/dispatch.ts"), ...args],
          {
            cwd: root,
            env,
            stdin: "ignore",
            stdout: "pipe",
            stderr: "pipe",
            timeout: 30_000,
          }
        );
        const [exit, out, err] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        return { exit, out, err };
      }
      async function good(root: string, ...args: string[]) {
        const { exit, out, err } = await cli(root, ...args);
        assert.equal(exit, 0, `${root} ${args[0]}: ${out}${err}`);
        return out;
      }
      const issue = async (title: string) => {
        const { key } = await api("POST", "/api/v1/issues", {
          project: "ROLLOUT",
          title,
          force: true,
          spec: "# Fixture\n\nInspect the two buoys.\n",
        });
        assert.match(key, /^ROLLOUT-\d+$/);
        await api("PATCH", `/api/v1/issues/${key}`, { status: "in_progress" });
        return key as string;
      };
      const pictureA = resolve(work, "north-buoy.png");
      const pictureB = resolve(work, "south-buoy.png");
      await Promise.all([Bun.write(pictureA, png), Bun.write(pictureB, png)]);
      await api("POST", "/api/v1/projects", {
        key: "ROLLOUT",
        name: "Dispatch ask rollout fixture",
      });
      const snapshot = async (key: string) => ({
        asks: await api("GET", `/api/v1/issues/${key}/asks`),
        artifacts: (await api("GET", `/api/v1/issues/${key}/artifacts?include_deleted=true`))
          .map(({ slug, versions }: { slug: string; versions: { number: number }[] }) => [
            slug,
            versions.map((v) => v.number),
          ])
          .sort(),
      });
      async function check(name: string, probe: () => Promise<void>) {
        count++;
        try {
          await probe();
          console.log("CASE", JSON.stringify({ server, name, status: "RAN", outcome: "pass" }));
        } catch (error) {
          failures.push(`${server} ${name}`);
          console.log(
            "CASE",
            JSON.stringify({ server, name, status: "RAN", outcome: "fail", error: String(error) })
          );
        }
      }
      const combinations = previousServer
        ? [[candidate, candidate]]
        : [
            [previous, previous],
            [candidate, previous],
            [previous, candidate],
          ];
      for (const [creator, editor] of combinations) {
        await check(
          `create with ${creator === candidate ? "candidate" : "previous"} CLI, then reword with ${editor === candidate ? "candidate" : "previous"} CLI`,
          async () => {
            const key = await issue("Reword the ask during the binary rollout");
            await api("POST", `/api/v1/issues/${key}/artifacts`, {
              name: "chart.md",
              content: "# Chart\n\nThe inlet is east of the pier.\n",
            });
            const target = `dispatch://${key}/artifact/chart-md`;
            const north = `dispatch://${key}/artifact/north-buoy-png@v1`;
            const south = `dispatch://${key}/artifact/south-buoy-png@v1`;
            const opened = await good(
              creator,
              "ask",
              "--issue",
              key,
              "--question",
              beforeWording,
              "--ref",
              target,
              "--image",
              pictureA,
              "--image",
              pictureB
            );
            const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
            assert.ok(id, opened);
            const route = `/api/v1/asks/${id}`;
            const { ask: before } = await api("GET", route);
            for (const attachment of [`Ref: ${target}`, north, south])
              assert.ok(before.question.includes(attachment), before.question);
            const changed = join(work, `${key}-reword.md`);
            await Bun.write(changed, afterWording);
            await good(editor, "edit-ask", "--ask", id, "--question-file", changed);
            const { ask: after } = await api("GET", route);
            const displayed = await good(candidate, "read", "--ref", `dispatch://${key}/ask/${id}`);
            assert.ok(after.question.startsWith(afterWording), after.question);
            for (const attachment of [`Ref: ${target}`, north, south])
              assert.ok(
                after.question.includes(attachment),
                `after reword missing ${attachment}: ${after.question}`
              );
            const mentions = displayed.split("\n").filter((line) => line.startsWith("- mentions "));
            assert.ok(
              mentions.some(
                (line) =>
                  line === `- mentions artifact ${target}` ||
                  line.startsWith(`- mentions artifact ${target} `)
              ),
              displayed
            );
          }
        );
      }
      if (previousServer) {
        await check(
          "older server refuses unsupported long picture ask before uploading or accepts both pictures",
          async () => {
            const key = await issue("Legacy server picture length limit");
            const before = await snapshot(key);
            const question = `What changed? ${"q".repeat(953)}`;
            assert.equal(question.length, 967);
            const result = await cli(
              candidate,
              "ask",
              "--issue",
              key,
              "--question",
              question,
              "--image",
              pictureA,
              "--image",
              pictureB
            );
            const after = await snapshot(key);
            if (result.exit === 0) {
              assert.equal(after.asks.length, before.asks.length + 1);
              const id = /^Asked ([0-9a-f-]{36}) on /m.exec(result.out)?.[1];
              assert.ok(id);
              const { ask } = await api("GET", `/api/v1/asks/${id}`);
              assert.ok(ask.question.includes(`dispatch://${key}/artifact/north-buoy-png@v1`));
              assert.ok(ask.question.includes(`dispatch://${key}/artifact/south-buoy-png@v1`));
            } else {
              assert.deepEqual(
                after,
                before,
                "a refused old-server ask changed the image or ask inventory"
              );
              assert.match(
                result.out + result.err,
                /(?:1000|1,000).*?(?:UTF-16|characters)|(?:UTF-16|characters).*?(?:1000|1,000)/s
              );
            }
          }
        );
      }
    } finally {
      await stack.stop();
    }
  }
  assert.equal(count, 5, "UNKNOWN: some rollout cases did not run");
  assert.deepEqual(failures, []);
} finally {
  await rm(work, { recursive: true, force: true });
}
