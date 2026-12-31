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
      // The CLI's settings name the server the stack runs now, which an upgrade changes.
      const env = () =>
        dispatchCliEnvironment({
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
            env: env(),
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
        asks: await api("GET", `/api/v1/issues/${key}/asks?state=all`),
        artifacts: await api("GET", `/api/v1/issues/${key}/artifacts?include_deleted=true`),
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
      const inlineEditor = previousServer ? candidate : previous;
      await check(
        `create with an inline-cited --ref using the candidate CLI, then reword with the ${previousServer ? "candidate" : "previous"} CLI`,
        async () => {
          const key = await issue("Reword the ask that cites its chart inline");
          await api("POST", `/api/v1/issues/${key}/artifacts`, {
            name: "chart.md",
            content: "# Chart\n\nThe inlet is east of the pier.\n",
          });
          const target = `dispatch://${key}/artifact/chart-md`;
          const inlineQuestion = `Read ${target} before answering. ${beforeWording}`;
          const opened = await good(
            candidate,
            "ask",
            "--issue",
            key,
            "--question",
            inlineQuestion,
            "--ref",
            target
          );
          const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
          assert.ok(id, opened);
          const readState = async () => {
            const { ask } = await api("GET", `/api/v1/asks/${id}`);
            const displayed = await good(candidate, "read", "--ref", `dispatch://${key}/ask/${id}`);
            assert.match(displayed, /\nLinks:\n/);
            assert.doesNotMatch(displayed, /\nLinks:\n- unavailable/);
            const refs = Array.from(displayed.matchAll(/^- mentions artifact (\S+)(?: |$)/gm));
            return { question: ask.question, refs: refs.map((match) => match[1]) };
          };
          const before = await readState();
          assert.ok(before.question.startsWith(inlineQuestion), before.question);
          assert.deepEqual(before.refs, [target]);

          const changed = join(work, `${key}-reword.md`);
          await Bun.write(changed, afterWording);
          await good(inlineEditor, "edit-ask", "--ask", id, "--question-file", changed);
          const after = await readState();
          assert.deepEqual(
            after,
            { question: `${afterWording}\n\nRef: ${target}`, refs: [target] },
            `ask ${id} after reword must keep ${target}; before=${JSON.stringify(before)} after=${JSON.stringify(after)}`
          );
          assert.equal(
            before.question,
            previousServer ? `${inlineQuestion}\n\nRef: ${target}` : inlineQuestion
          );
        }
      );
      // An ask the candidate CLI opens with a reference to chart.md and the north buoy picture.
      async function openPictured(title: string) {
        const key = await issue(title);
        await api("POST", `/api/v1/issues/${key}/artifacts`, {
          name: "chart.md",
          content: "# Chart\n\nThe inlet is east of the pier.\n",
        });
        const target = `dispatch://${key}/artifact/chart-md`;
        const opened = await good(
          candidate,
          "ask",
          "--issue",
          key,
          "--question",
          beforeWording,
          "--ref",
          target,
          "--image",
          pictureA
        );
        const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
        assert.ok(id, opened);
        const route = `/api/v1/asks/${id}`;
        const picture = (name: string) =>
          `![${name}.png](dispatch://${key}/artifact/${name}-png@v1)`;
        const { ask } = await api("GET", route);
        assert.equal(
          ask.question,
          `${beforeWording}\n\nRef: ${target}\n\n${picture("north-buoy")}`
        );
        return { key, id, route, target, picture };
      }
      await check(
        `the candidate CLI's --ref with --urgency, which the ${previousServer ? "previous server would drop, is refused before any write" : "candidate server applies in one edit"}`,
        async () => {
          const { key, id, route, picture } = await openPictured("Change reference and urgency");
          await api("POST", `/api/v1/issues/${key}/artifacts`, {
            name: "tide.md",
            content: "# Tide\n\nHigh water is at noon.\n",
          });
          const other = `dispatch://${key}/artifact/tide-md`;
          const before = await snapshot(key);
          const result = await cli(
            candidate,
            "edit-ask",
            "--ask",
            id,
            "--ref",
            other,
            "--urgency",
            "high"
          );
          const output = result.out + result.err;
          if (previousServer) {
            assert.notEqual(result.exit, 0, output);
            assert.deepEqual(await snapshot(key), before, "a refused mixed edit changed the issue");
            return;
          }
          assert.equal(result.exit, 0, output);
          const { ask } = await api("GET", route);
          assert.equal(
            ask.question,
            `${beforeWording}\n\nRef: ${other}\n\n${picture("north-buoy")}`
          );
          assert.equal(ask.urgency, "high");
        }
      );
      await check(
        `the candidate CLI's --image with no new wording is ${previousServer ? "refused before any upload" : "the ask's new picture"}`,
        async () => {
          const { key, id, route, target, picture } = await openPictured(
            "Replace the buoy picture"
          );
          const before = await snapshot(key);
          const result = await cli(candidate, "edit-ask", "--ask", id, "--image", pictureB);
          const output = result.out + result.err;
          if (previousServer) {
            assert.notEqual(result.exit, 0, output);
            assert.deepEqual(
              await snapshot(key),
              before,
              "a refused picture edit changed the asks or the artifacts"
            );
            return;
          }
          assert.equal(result.exit, 0, output);
          const { ask } = await api("GET", route);
          assert.equal(
            ask.question,
            `${beforeWording}\n\nRef: ${target}\n\n${picture("south-buoy")}`
          );
        }
      );
      await check("the candidate CLI's --image with new wording replaces the picture", async () => {
        const { key, id, route, target, picture } = await openPictured(
          "Reword and replace a picture"
        );
        const changed = join(work, `${key}-reword.md`);
        await Bun.write(changed, afterWording);
        await good(
          candidate,
          "edit-ask",
          "--ask",
          id,
          "--question-file",
          changed,
          "--image",
          pictureB
        );
        const { ask } = await api("GET", route);
        assert.equal(ask.question, `${afterWording}\n\nRef: ${target}\n\n${picture("south-buoy")}`);
      });
      await check(
        "the candidate CLI's --clear-images with new wording keeps the reference",
        async () => {
          const { key, id, route, target } = await openPictured("Reword and clear a picture");
          const changed = join(work, `${key}-reword.md`);
          await Bun.write(changed, afterWording);
          await good(
            candidate,
            "edit-ask",
            "--ask",
            id,
            "--question-file",
            changed,
            "--clear-images"
          );
          const { ask } = await api("GET", route);
          assert.equal(ask.question, `${afterWording}\n\nRef: ${target}`);
        }
      );
      await check(
        "the candidate CLI's reword of a standalone ask, named by its bare ID, at a named delete count keeps the reference and picture",
        async () => {
          const { key, id, route, target, picture } = await openPictured(
            "Reword at a named delete count"
          );
          const changed = join(work, `${key}-reword.md`);
          await Bun.write(changed, afterWording);
          await good(
            candidate,
            "edit-ask",
            "--ask",
            id,
            "--question-file",
            changed,
            "--delete-count",
            "0"
          );
          const { ask } = await api("GET", route);
          assert.equal(
            ask.question,
            `${afterWording}\n\nRef: ${target}\n\n${picture("north-buoy")}`
          );
        }
      );
      await check(
        "the candidate CLI's --image with wording its picture line takes past 1,000 units edits the ask",
        async () => {
          const { key, id, route, target, picture } = await openPictured(
            "Reword past the create limit"
          );
          const question = `What changed? ${"q".repeat(951)}😀`;
          assert.equal(question.length, 967);
          const changed = join(work, `${key}-long.md`);
          await Bun.write(changed, question);
          await good(
            candidate,
            "edit-ask",
            "--ask",
            id,
            "--question-file",
            changed,
            "--image",
            pictureB
          );
          const stored = `${question}\n\nRef: ${target}\n\n${picture("south-buoy")}`;
          assert.ok(stored.length > 1000, `the stored question is ${stored.length} units`);
          const { ask } = await api("GET", route);
          assert.equal(ask.question, stored);
        }
      );
      await check(
        "the candidate CLI refuses before any upload, in the call and in --dry-run, what the server refuses after its first upload: repeated option labels, also once Go reads a lone surrogate as U+FFFD, a NUL character, a picture whose file name is only a space, and a picture named as the issue's decisions document",
        async () => {
          const { key, id } = await openPictured("Refuse repeated labels before any upload");
          const changed = join(work, `${key}-labels.md`);
          await Bun.write(changed, afterWording);
          const nameless = resolve(work, " ");
          await Bun.write(nameless, png);
          const decisions = resolve(work, "decisions.md");
          await Bun.write(decisions, png);
          const before = await snapshot(key);
          const calls = [
            ["ask", "--issue", key, "--question", beforeWording],
            ["edit-ask", "--ask", id, "--question-file", changed],
          ];
          // Each refusal shows the code the server would answer with, or names the picture; the
          // decisions picture shows the server's own refusal where it has a preflight.
          const refused: [string[], RegExp | string | undefined][] = [
            [["--option", "Yes", "--option", "Yes", "--image", pictureB], /INVALID_ASK:/],
            [
              [
                "--options-json",
                JSON.stringify([{ label: "\ud800" }, { label: "\ufffd" }]),
                "--image",
                pictureB,
              ],
              /INVALID_ASK:/,
            ],
            [
              [
                "--options-json",
                JSON.stringify([{ label: "Ye\u0000s" }, { label: "No" }]),
                "--image",
                pictureB,
              ],
              /NUL_CHARACTER:.*options\[0\]\.label/,
            ],
            [["--image", pictureB, "--image", nameless], nameless],
            [["--image", pictureB, "--image", decisions], previousServer ? decisions : undefined],
          ];
          for (const call of calls) {
            for (const [flags, problem] of refused) {
              for (const dryRun of [[], ["--dry-run"]]) {
                const result = await cli(candidate, ...call, ...dryRun, ...flags);
                const output = result.out + result.err;
                assert.notEqual(result.exit, 0, output);
                if (typeof problem === "string") assert.ok(output.includes(problem), output);
                if (problem instanceof RegExp) assert.match(output, problem);
                assert.deepEqual(
                  await snapshot(key),
                  before,
                  `${[call[0], ...dryRun, ...flags].join(" ")} changed the asks or the artifacts`
                );
              }
            }
          }
          // The control: the same ask with two labels uploads its picture and opens.
          await good(
            candidate,
            "ask",
            "--issue",
            key,
            "--question",
            beforeWording,
            "--option",
            "Yes",
            "--option",
            "No",
            "--image",
            pictureB
          );
          const after = await snapshot(key);
          assert.notDeepEqual(after.asks, before.asks);
          // The upload stored one picture version.
          const versions = (held: typeof before) =>
            held.artifacts.reduce(
              (count: number, artifact: { versions?: unknown[] }) =>
                count + (artifact.versions?.length ?? 0),
              0
            );
          assert.equal(versions(after), versions(before) + 1);
        }
      );
      if (!previousServer) {
        // The candidate server records what an ask attaches. An older server has no such record,
        // so these two cases run on the candidate server alone.
        await check(
          "a picture the wording shows stays attached through a reword that does not show it",
          async () => {
            const key = await issue("Reword past a picture the wording shows");
            const shown = `![north-buoy.png](dispatch://${key}/artifact/north-buoy-png@v1)`;
            const wording = `Is this the buoy? ${shown}`;
            const opened = await good(
              candidate,
              "ask",
              "--issue",
              key,
              "--question",
              wording,
              "--image",
              pictureA
            );
            const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
            assert.ok(id, opened);
            const route = `/api/v1/asks/${id}`;
            assert.equal((await api("GET", route)).ask.question, wording);
            const changed = join(work, `${key}-reword.md`);
            await Bun.write(changed, afterWording);
            await good(candidate, "edit-ask", "--ask", id, "--question-file", changed);
            assert.equal((await api("GET", route)).ask.question, `${afterWording}\n\n${shown}`);
          }
        );
        await check("--clear-images keeps a paragraph of pictures the author typed", async () => {
          const key = await issue("Clear the pictures past a typed one");
          await good(
            candidate,
            "ask",
            "--issue",
            key,
            "--question",
            "Upload the south buoy.",
            "--image",
            pictureB
          );
          const typed = `${beforeWording}\n\n![south-buoy.png](dispatch://${key}/artifact/south-buoy-png@v1)`;
          const attached = `![north-buoy.png](dispatch://${key}/artifact/north-buoy-png@v1)`;
          const opened = await good(
            candidate,
            "ask",
            "--issue",
            key,
            "--question",
            typed,
            "--image",
            pictureA
          );
          const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
          assert.ok(id, opened);
          const route = `/api/v1/asks/${id}`;
          assert.equal((await api("GET", route)).ask.question, `${typed}\n\n${attached}`);
          await good(candidate, "edit-ask", "--ask", id, "--clear-images");
          assert.equal((await api("GET", route)).ask.question, typed);
          const changed = join(work, `${key}-reword.md`);
          await Bun.write(changed, afterWording);
          await good(candidate, "edit-ask", "--ask", id, "--question-file", changed);
          assert.equal((await api("GET", route)).ask.question, afterWording);
        });
      }
      if (previousServer) {
        await check(
          "older server refuses a 967-unit ask whose pictures exceed its rendered question limit",
          async () => {
            const key = await issue("Legacy server picture length limit");
            const question = `What changed? ${"q".repeat(951)}😀`;
            assert.equal(question.length, 967);
            const before = await snapshot(key);
            assert.deepEqual(before.asks, []);
            assert.ok(before.artifacts.some((row: { slug: string }) => row.slug === "spec"));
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
            const output = result.out + result.err;
            assert.notEqual(result.exit, 0, output);
            assert.match(output, /CAP_EXCEEDED/);
            assert.deepEqual(
              after.asks,
              before.asks,
              "a refused old-server ask changed the ask inventory"
            );
            assert.deepEqual(
              after.artifacts,
              before.artifacts,
              "a refused old-server ask changed the artifact inventory"
            );
          }
        );
        await check(
          "an ask the candidate CLI opens on the previous server with wording that ends inside a fenced code block keeps its reference and picture through the server upgrade and a question-only edit",
          async () => {
            const key = await issue(
              "Keep a fenced ask's reference and picture through the upgrade"
            );
            await api("POST", `/api/v1/issues/${key}/artifacts`, {
              name: "chart.md",
              content: "# Chart\n\nThe inlet is east of the pier.\n",
            });
            const target = `dispatch://${key}/artifact/chart-md`;
            const picture = (version: number) =>
              `![north-buoy.png](dispatch://${key}/artifact/north-buoy-png@v${version})`;
            const fenced = "Which buoy does this log name?\n\n~~~text\nbuoy 7, east of the pier";
            // Dispatch stores the wording with each CR LF and lone CR as LF, so all three asks
            // store the same wording, each with its own version of the picture.
            const wordings = [
              fenced,
              fenced.replaceAll("\n", "\r"),
              fenced.replaceAll("\n", "\r\n"),
            ];
            const ids: string[] = [];
            for (const [index, wording] of wordings.entries()) {
              const opened = await good(
                candidate,
                "ask",
                "--issue",
                key,
                "--question",
                wording,
                "--ref",
                target,
                "--image",
                pictureA
              );
              const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
              assert.ok(id, opened);
              ids.push(id);
              assert.equal(
                (await api("GET", `/api/v1/asks/${id}`)).ask.question,
                `${fenced}\n~~~\n\nRef: ${target}\n\n${picture(index + 1)}`,
                `wording ${JSON.stringify(wording)}`
              );
            }
            const listsEditPreflight = async () =>
              ((await api("GET", "/api/v2")).items as { path: string }[]).some(
                (item) => item.path === "/api/v2/asks/{id}/preflight"
              );
            assert.equal(
              await listsEditPreflight(),
              false,
              "the previous server lists the preflight"
            );
            await stack.upgrade(candidate);
            assert.equal(
              await listsEditPreflight(),
              true,
              "the upgraded server lists no preflight"
            );
            console.log("UPGRADE", JSON.stringify({ from: previousSHA, to: candidateSHA }));
            const changed = join(work, `${key}-reword.md`);
            await Bun.write(changed, afterWording);
            for (const [index, id] of ids.entries()) {
              await good(candidate, "edit-ask", "--ask", id, "--question-file", changed);
              assert.equal(
                (await api("GET", `/api/v1/asks/${id}`)).ask.question,
                `${afterWording}\n\nRef: ${target}\n\n${picture(index + 1)}`,
                `wording ${JSON.stringify(wordings[index])}`
              );
            }
          }
        );
      }
    } finally {
      await stack.stop();
    }
  }
  assert.equal(count, 24, "UNKNOWN: some rollout cases did not run");
  assert.deepEqual(failures, []);
} finally {
  await rm(work, { recursive: true, force: true });
}
