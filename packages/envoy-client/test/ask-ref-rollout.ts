import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { dispatchCliEnvironment } from "./dispatch-child-environment";
import { startDispatchStack } from "./dispatch-stack";

const previous = process.env["ASK_ROLLOUT_PREVIOUS"] ?? "";
const previousSHA = process.env["ASK_ROLLOUT_PREVIOUS_SHA"];
const candidateSHA = process.env["ASK_ROLLOUT_CANDIDATE_SHA"];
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
process.env["LEGION_PROOF_DEADLINE_MS"] = String(Date.now() + 720_000);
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
          path: process.env["PATH"],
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
      // A server takes the dry run of an ask edit when its route list names dry_run among the
      // query keys of PATCH /api/v2/asks/{id}. The previous release lists no query keys.
      const editTakesDryRun = async () => {
        const { items } = (await api("GET", "/api/v2")) as {
          items: { method: string; path: string; query?: unknown }[];
        };
        return items.some(
          ({ method, path, query }) =>
            method === "PATCH" &&
            path === "/api/v2/asks/{id}" &&
            Array.isArray(query) &&
            query.includes("dry_run")
        );
      };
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
      // The picture versions the issue's artifacts hold.
      const versions = (held: { artifacts: { versions?: unknown[] }[] }) =>
        held.artifacts.reduce((total, artifact) => total + (artifact.versions?.length ?? 0), 0);
      // The candidate CLI runs args, then args with --dry-run: each exits nonzero, its output
      // matches refusal when one is given, and neither changes the issue's asks or artifacts.
      async function refusedUnchanged(key: string, args: string[], refusal?: RegExp) {
        const before = await snapshot(key);
        for (const dryRun of [[], ["--dry-run"]]) {
          const result = await cli(candidate, ...args, ...dryRun);
          const output = result.out + result.err;
          assert.notEqual(result.exit, 0, output);
          if (refusal !== undefined) assert.match(output, refusal);
          assert.deepEqual(
            await snapshot(key),
            before,
            `${[...args, ...dryRun].join(" ")} changed the asks or the artifacts`
          );
        }
      }
      // The candidate CLI sends no pictures to a server whose ask write takes no dry run, so on the
      // previous server the previous CLI opens the pictured ask and the candidate CLI rewords it:
      // the order that ships the CLI first.
      const combinations = previousServer
        ? [[previous, candidate]]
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
      // An ask with a reference to chart.md and the north buoy picture. The candidate CLI sends an
      // older server no pictures, so on the previous server the previous CLI opens it.
      async function openPictured(title: string) {
        const key = await issue(title);
        await api("POST", `/api/v1/issues/${key}/artifacts`, {
          name: "chart.md",
          content: "# Chart\n\nThe inlet is east of the pier.\n",
        });
        const target = `dispatch://${key}/artifact/chart-md`;
        const opened = await good(
          previousServer ? previous : candidate,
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
      // On the previous server the CLI also refuses this edit because it has no new wording, so
      // the case cannot tell the picture refusal apart: the two edits with new wording and the new
      // ask below are that refusal's controls.
      await check(
        `the candidate CLI's --image with no new wording ${previousServer ? "is refused before any upload, in the call and in --dry-run" : "is the ask's new picture"}`,
        async () => {
          const { key, id, route, target, picture } = await openPictured(
            "Replace the buoy picture"
          );
          const edit = ["edit-ask", "--ask", id, "--image", pictureB];
          if (previousServer) {
            await refusedUnchanged(key, edit);
            return;
          }
          await good(candidate, ...edit);
          const { ask } = await api("GET", route);
          assert.equal(
            ask.question,
            `${beforeWording}\n\nRef: ${target}\n\n${picture("south-buoy")}`
          );
        }
      );
      await check(
        `the candidate CLI's --image with new wording ${previousServer ? "is refused before any upload, in the call and in --dry-run" : "replaces the picture"}`,
        async () => {
          const { key, id, route, target, picture } = await openPictured(
            "Reword and replace a picture"
          );
          const changed = join(work, `${key}-reword.md`);
          await Bun.write(changed, afterWording);
          const edit = ["edit-ask", "--ask", id, "--question-file", changed, "--image", pictureB];
          if (previousServer) {
            await refusedUnchanged(key, edit);
            return;
          }
          await good(candidate, ...edit);
          const { ask } = await api("GET", route);
          assert.equal(
            ask.question,
            `${afterWording}\n\nRef: ${target}\n\n${picture("south-buoy")}`
          );
        }
      );
      await check(
        `the candidate CLI's --clear-images with new wording ${previousServer ? "is refused before any write, in the call and in --dry-run" : "keeps the reference"}`,
        async () => {
          const { key, id, route, target } = await openPictured("Reword and clear a picture");
          const changed = join(work, `${key}-reword.md`);
          await Bun.write(changed, afterWording);
          const edit = ["edit-ask", "--ask", id, "--question-file", changed, "--clear-images"];
          if (previousServer) {
            await refusedUnchanged(key, edit);
            return;
          }
          await good(candidate, ...edit);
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
        `the candidate CLI's ask with --image ${previousServer ? "is refused before any upload, in the call and in --dry-run, and opens without it" : "stores one ask and one picture version, and its --dry-run stores no ask and no picture"}`,
        async () => {
          const key = await issue("Open an ask with a picture");
          const ask = ["ask", "--issue", key, "--question", beforeWording];
          const before = await snapshot(key);
          if (previousServer) {
            await refusedUnchanged(key, [...ask, "--image", pictureA]);
            // The control: the same ask with no picture opens.
            await good(candidate, ...ask);
            const after = await snapshot(key);
            assert.equal(after.asks.length, before.asks.length + 1);
            assert.equal(versions(after), versions(before));
            return;
          }
          // The create's dry run keeps only the record of its comparison, which no snapshot holds.
          await good(candidate, ...ask, "--image", pictureA, "--dry-run");
          assert.deepEqual(await snapshot(key), before, "a dry run changed the asks or artifacts");
          await good(candidate, ...ask, "--image", pictureA);
          const after = await snapshot(key);
          assert.equal(after.asks.length, before.asks.length + 1);
          assert.equal(versions(after), versions(before) + 1);
        }
      );
      await check(
        `a 967-unit question whose reference footer takes it past 1,000 units ${previousServer ? "is refused before any write, in the call and in --dry-run, and opens without the reference" : "opens with its reference"}`,
        async () => {
          const key = await issue("Count the authored question");
          await api("POST", `/api/v1/issues/${key}/artifacts`, {
            name: "chart.md",
            content: "# Chart\n\nThe inlet is east of the pier.\n",
          });
          const target = `dispatch://${key}/artifact/chart-md`;
          const question = `What changed? ${"q".repeat(951)}😀`;
          assert.equal(question.length, 967);
          const rendered = `${question}\n\nRef: ${target}`;
          assert.ok(rendered.length > 1000, `the rendered question is ${rendered.length} units`);
          if (previousServer) {
            await refusedUnchanged(
              key,
              ["ask", "--issue", key, "--question", question, "--ref", target],
              /CAP_EXCEEDED/
            );
            // The control: the same wording with no reference opens.
            const opened = await good(candidate, "ask", "--issue", key, "--question", question);
            const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
            assert.ok(id, opened);
            assert.equal((await api("GET", `/api/v1/asks/${id}`)).ask.question, question);
            return;
          }
          const opened = await good(
            candidate,
            "ask",
            "--issue",
            key,
            "--question",
            question,
            "--ref",
            target
          );
          const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
          assert.ok(id, opened);
          assert.equal((await api("GET", `/api/v1/asks/${id}`)).ask.question, rendered);
        }
      );
      if (!previousServer) {
        // The candidate server checks an ask with pictures and records what it attaches. An older
        // server does neither, so the candidate CLI sends it no pictures, and these cases run on
        // the candidate server alone.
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
          "the candidate CLI and server refuse before any upload, in the call and in --dry-run, what an ask's write refuses after its first upload: repeated option labels, also once Go reads a lone surrogate as U+FFFD, a NUL character, a picture whose file name is only a space, and a picture named as the issue's decisions document",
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
            const refused = [
              ["--option", "Yes", "--option", "Yes", "--image", pictureB],
              [
                "--options-json",
                JSON.stringify([{ label: "\ud800" }, { label: "\ufffd" }]),
                "--image",
                pictureB,
              ],
              [
                "--options-json",
                JSON.stringify([{ label: "Ye\u0000s" }, { label: "No" }]),
                "--image",
                pictureB,
              ],
              ["--image", pictureB, "--image", nameless],
              ["--image", pictureB, "--image", decisions],
            ];
            for (const call of calls) {
              for (const flags of refused) await refusedUnchanged(key, [...call, ...flags]);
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
            assert.equal(after.asks.length, before.asks.length + 1);
            assert.equal(versions(after), versions(before) + 1);
          }
        );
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
        // The ask of the next case, which the case after the upgrade edits again.
        let shownThenDropped: { id: string; key: string; attachments: string } | undefined;
        await check(
          "on the previous server, the candidate CLI rewords an ask the previous CLI opened with a reference and a picture, first with wording that shows the picture and the reference address mid-question, then with wording that shows neither, and the reference footer and picture paragraph stay at each step",
          async () => {
            const { key, id, route, target, picture } = await openPictured(
              "Show the attached picture in the wording, then reword past it"
            );
            const attachments = `\n\nRef: ${target}\n\n${picture("north-buoy")}`;
            shownThenDropped = { id, key, attachments };
            const shown = `Is ${picture("north-buoy")} the buoy that ${target} marks?`;
            const stored: string[] = [];
            for (const [index, wording] of [shown, afterWording].entries()) {
              const changed = join(work, `${key}-reword-${index}.md`);
              await Bun.write(changed, wording);
              await good(candidate, "edit-ask", "--ask", id, "--question-file", changed);
              stored.push((await api("GET", route)).ask.question);
            }
            assert.deepEqual(stored, [`${shown}${attachments}`, `${afterWording}${attachments}`]);
          }
        );
        await check(
          "on the previous server, the candidate CLI puts a closing fence before the reference and the pictures when the wording ends inside a fenced code block, in a question-only edit of an ask the previous CLI opened and in an ask with a reference, and each ask keeps both through the server upgrade and a later question-only edit",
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
            // Dispatch stores the wording with each CR LF and lone CR as LF, so all three edits
            // store the same wording, each ask with its own version of the picture.
            const wordings = [
              fenced,
              fenced.replaceAll("\n", "\r"),
              fenced.replaceAll("\n", "\r\n"),
            ];
            const asks: { id: string; attachments: string }[] = [];
            for (const [index, wording] of wordings.entries()) {
              const opened = await good(
                previous,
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
              const attachments = `\n\nRef: ${target}\n\n${picture(index + 1)}`;
              assert.equal(
                (await api("GET", route)).ask.question,
                `${beforeWording}${attachments}`
              );
              await good(candidate, "edit-ask", "--ask", id, "--question", wording);
              assert.equal(
                (await api("GET", route)).ask.question,
                `${fenced}\n~~~${attachments}`,
                `wording ${JSON.stringify(wording)}`
              );
              asks.push({ id, attachments });
            }
            const opened = await good(
              candidate,
              "ask",
              "--issue",
              key,
              "--question",
              fenced,
              "--ref",
              target
            );
            const id = /^Asked ([0-9a-f-]{36}) on /m.exec(opened)?.[1];
            assert.ok(id, opened);
            assert.equal(
              (await api("GET", `/api/v1/asks/${id}`)).ask.question,
              `${fenced}\n~~~\n\nRef: ${target}`
            );
            asks.push({ id, attachments: `\n\nRef: ${target}` });
            assert.equal(
              await editTakesDryRun(),
              false,
              "the previous server takes the edit's dry run"
            );
            await stack.upgrade(candidate);
            assert.equal(
              await editTakesDryRun(),
              true,
              "the upgraded server takes no dry run of the edit"
            );
            console.log("UPGRADE", JSON.stringify({ from: previousSHA, to: candidateSHA }));
            const changed = join(work, `${key}-reword.md`);
            await Bun.write(changed, afterWording);
            for (const { id, attachments } of asks) {
              await good(candidate, "edit-ask", "--ask", id, "--question-file", changed);
              assert.equal(
                (await api("GET", `/api/v1/asks/${id}`)).ask.question,
                `${afterWording}${attachments}`,
                `ask ${id}`
              );
            }
          }
        );
        await check(
          "after the server upgrade, the ask the candidate CLI reworded past the picture its wording showed keeps its reference and picture through a question-only edit",
          async () => {
            assert.ok(shownThenDropped, "UNKNOWN: the case before the upgrade left no ask");
            const { id, key, attachments } = shownThenDropped;
            assert.ok(await editTakesDryRun(), "the server was not upgraded");
            const changed = join(work, `${key}-upgraded.md`);
            await Bun.write(changed, beforeWording);
            await good(candidate, "edit-ask", "--ask", id, "--question-file", changed);
            assert.equal(
              (await api("GET", `/api/v1/asks/${id}`)).ask.question,
              `${beforeWording}${attachments}`
            );
          }
        );
      }
    } finally {
      await stack.stop();
    }
  }
  assert.equal(count, 27, "UNKNOWN: some rollout cases did not run");
  assert.deepEqual(failures, []);
} finally {
  await rm(work, { recursive: true, force: true });
}
