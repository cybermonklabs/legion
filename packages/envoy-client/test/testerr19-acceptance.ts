// INFRA-10262 tester scenario (round 19). It starts a Dispatch server from the previous release and
// one from this tree, and runs the real dispatch CLI of both trees against each with the agent token,
// as an agent does. Each row prints one ROW line; the run ends with a SUMMARY line that names every
// expected row that did not run (UNKNOWN), so a short run never reads as a pass.
import assert from "node:assert/strict";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { dispatchCliEnvironment } from "./dispatch-child-environment";
import { startDispatchStack } from "./dispatch-stack";

const previous = process.env.TESTER_PREVIOUS ?? "";
const previousSHA = process.env.TESTER_PREVIOUS_SHA ?? "";
const candidateSHA = process.env.TESTER_CANDIDATE_SHA ?? "";
const label = process.env.TESTER_LABEL ?? "acceptance";
assert.ok(previous && previousSHA && candidateSHA, "set TESTER_PREVIOUS and both revisions");

function git(cwd: string, ...args: string[]) {
  const result = Bun.spawnSync(["git", ...args], { cwd });
  return { exit: result.exitCode, out: result.stdout.toString().trim() };
}
const candidate = resolve(import.meta.dir, "../../..");
assert.equal(git(previous, "rev-parse", "HEAD").out, previousSHA);
assert.equal(git(candidate, "rev-parse", "HEAD").out, candidateSHA);
assert.notEqual(previousSHA, candidateSHA);
const parent = git(candidate, "rev-parse", "HEAD^");
const changed = git(candidate, "diff", "--name-only", "HEAD^", "HEAD");
console.log(
  "TREES",
  JSON.stringify({
    label,
    previous: previousSHA,
    candidate: candidateSHA,
    parent: parent.exit === 0 ? parent.out : "UNKNOWN (no parent in this clone)",
    changed_from_parent: changed.exit === 0 ? changed.out.split("\n") : "UNKNOWN",
  })
);

// An issue with chart.md and tide.md, and the picture line of a version Dispatch assigns there.
interface Fixture {
  key: string;
  chart: string;
  tide: string;
  line(name: string, version?: number): string;
}

interface Prod {
  original: string;
  edit1: string;
  edit2: string;
  current: string;
  options: { label: string; description: string }[];
  finder: string;
  verification: string;
  state: string;
}
const prod: Prod | undefined = process.env.TESTER_PROD_B64
  ? JSON.parse(Buffer.from(process.env.TESTER_PROD_B64, "base64").toString("utf8"))
  : undefined;

const work = await mkdtemp(join(tmpdir(), "testerr19-"));
process.env.LEGION_PROOF_DEADLINE_MS = String(Date.now() + 2_400_000);
const png = Buffer.from(
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==",
  "base64"
);
const north = resolve(work, "north-buoy.png");
const south = resolve(work, "south-buoy.png");
const blank = resolve(work, " ");
await Promise.all([Bun.write(north, png), Bun.write(south, png), Bun.write(blank, png)]);
const W1 = "Which buoy marks the eastern inlet?";
const W2 = "Which buoy marks the eastern inlet after dark?";
const W3 = "Which buoy marks the eastern inlet at low tide?";
const q1000 = `What changed? ${"q".repeat(984)}😀`;
const q1001 = `What changed? ${"q".repeat(985)}😀`;
assert.equal(q1000.length, 1000);
assert.equal(q1001.length, 1001);
const nineOptions = JSON.stringify(
  Array.from({ length: 9 }, (_, index) => ({ label: `Buoy ${index + 1}` }))
);
// The refusal texts the shared brief's decision 1 asks for, for a new ask and for an edit.
const askPictureRefusal = [
  /older than this CLI/,
  /cannot check an ask with pictures before they upload/,
  /without --image/,
  /retry after the server update/,
  /Nothing was uploaded or written/,
];
const editPictureRefusal = [
  /older than this CLI/,
  /cannot check an ask's picture change before it uploads or writes anything/,
  /without --image or --clear-images/,
  /retry after the server update/,
  /Nothing was uploaded or changed/,
];
const referenceNeedsWording = [/reference only together with new wording/];
const blankName = [/file name of only spaces/];
const footer = (text: string) => /\n\nRef: dispatch:\/\/\S+$/m.test(text);

const ran: string[] = [];
const failed: string[] = [];
async function row(
  server: string,
  id: string,
  kind: "check" | "control" | "behaviour",
  name: string,
  probe: () => Promise<string | undefined | void>
) {
  const key = `${server}:${id}`;
  ran.push(key);
  try {
    const note = await probe();
    console.log("ROW", JSON.stringify({ server, id, kind, name, outcome: "pass", note: note ?? "" }));
  } catch (error) {
    failed.push(key);
    console.log(
      "ROW",
      JSON.stringify({ server, id, kind, name, outcome: "fail", error: String(error).slice(0, 6000) })
    );
  }
}
// A control passes when the check it guards fails on the broken input.
async function mustFail(what: string, check: () => Promise<unknown>) {
  try {
    await check();
  } catch (error) {
    return `the check failed as it must: ${String(error).slice(0, 600)}`;
  }
  throw new Error(`control did not fire: ${what} passed on the broken input`);
}

const expected: string[] = [];
const phases = {
  previous: [
    "S0",
    "CTL-SNAP",
    "R1-a",
    "R1-b",
    "R1-CTL",
    "R1-dry",
    "R2-ref-with-wording",
    "R2-ref-alone",
    "R2-clear-with-wording",
    "R2-clear-alone",
    "R2-both",
    "R3-1000-ref",
    "R3-CTL-noref",
    "R3-1001",
    "R3-1000-ref-image",
    "R3-edit-1000",
    "R4-1001-image",
    "R4-server-refusal-image",
    "R4-options-9",
    "R4-blank-ask",
    "R4-blank-alone",
    "R4-blank-edit",
    "R4-blank-comment",
    "NR-ask-image",
    "NR-edit-image-wording",
    "NR-clear-images-wording",
    "NR-image-alone",
    "NR-clear-images-alone",
    "R5-P-pictured",
    "R5-block",
    "CTL-FOOTER",
    "PROD-history",
    "PROD-answered",
  ],
  upgraded: [
    "S0",
    "R5-UP-legacy-pictured",
    "R5-UP-legacy-ref",
    "R5-UP-replay",
    "R5-UP-block",
    "R5-UP-prod-history",
  ],
  candidate: [
    "S0",
    "CTL-SNAP",
    "R1-a",
    "R1-b",
    "R5-oldcli-reword",
    "R1-dry",
    "R2-ref-with-wording",
    "R2-ref-alone",
    "R2-clear-with-wording",
    "R2-clear-alone",
    "R2-both",
    "R3-1000-ref",
    "R3-CTL-noref",
    "R3-1001",
    "R3-1000-ref-image",
    "R3-edit-1000",
    "R4-1001-image",
    "R4-server-refusal-image",
    "R4-options-9",
    "R4-blank-ask",
    "R4-blank-alone",
    "R4-blank-edit",
    "R4-blank-comment",
    "NR-ask-image",
    "NR-edit-image-wording",
    "NR-clear-images-wording",
    "NR-image-alone",
    "NR-clear-images-alone",
    "R5-C-P-pictured",
    "R5-C-C-pictured-P-reword",
    "R5-C-P-C",
    "R5-block",
    "CTL-FOOTER",
    "PROD-current",
    "PROD-answered",
  ],
};
for (const [phase, ids] of Object.entries(phases)) for (const id of ids) expected.push(`${phase}:${id}`);

try {
  for (const server of ["previous", "candidate"] as const) {
    const onPrevious = server === "previous";
    const stack = await startDispatchStack({
      work: join(work, server),
      checkout: onPrevious ? previous : candidate,
    });
    let phase: string = server;
    try {
      const [database] = await stack.readDatabase((sql) => sql`select current_database() as name`);
      console.log(
        "STACK",
        JSON.stringify({ server, checkout: onPrevious ? previousSHA : candidateSHA, database: database.name })
      );
      const person = "tester@example.com";
      async function api(method: string, route: string, data?: unknown) {
        const reply = await fetch(stack.url + route, {
          method,
          headers: { "Content-Type": "application/json", "X-Dispatch-User": person },
          body: data === undefined ? undefined : JSON.stringify(data),
          signal: AbortSignal.timeout(20_000),
        });
        const text = await reply.text();
        assert.ok(reply.ok, `${method} ${route}: ${reply.status} ${text}`);
        return text === "" ? {} : JSON.parse(text);
      }
      const state = join(work, server, "cli");
      async function cliAt(url: string, root: string, ...args: string[]) {
        const child = Bun.spawn(
          [process.execPath, join(root, "packages/envoy-client/bin/dispatch.ts"), ...args],
          {
            cwd: root,
            env: dispatchCliEnvironment({
              path: process.env.PATH,
              state,
              session: "session-testerr19",
              url,
              token: stack.token,
            }),
            stdin: "ignore",
            stdout: "pipe",
            stderr: "pipe",
            timeout: 60_000,
          }
        );
        const [exit, out, err] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        return { exit, out, err };
      }
      const cli = (root: string, ...args: string[]) => cliAt(stack.url, root, ...args);
      const C = candidate;
      const P = previous;
      const who = (root: string) => (root === C ? "candidate CLI" : "previous CLI");
      async function good(root: string, ...args: string[]) {
        const { exit, out, err } = await cli(root, ...args);
        assert.equal(exit, 0, `${who(root)} ${args.join(" ")}: ${out}${err}`);
        return out;
      }
      async function open(root: string, ...args: string[]) {
        const out = await good(root, "ask", ...args);
        const id = /^Asked ([0-9a-f-]{36}) on /m.exec(out)?.[1];
        assert.ok(id, out);
        return id;
      }
      async function file(name: string, text: string) {
        const path = join(work, `${name}-${crypto.randomUUID()}.md`);
        await Bun.write(path, text);
        return path;
      }
      async function reword(root: string, id: string, text: string, ...extra: string[]) {
        return good(root, "edit-ask", "--ask", id, "--question-file", await file("wording", text), ...extra);
      }
      async function question(id: string): Promise<string> {
        return (await api("GET", `/api/v1/asks/${id}`)).ask.question;
      }
      async function mentions(key: string, id: string) {
        const out = await good(C, "read", "--ref", `dispatch://${key}/ask/${id}`);
        return Array.from(out.matchAll(/^- mentions artifact (\S+)(?: |$)/gm)).map((m) => m[1]);
      }
      async function keeps(key: string, id: string, want: string, mentioned: string[], absent: string[] = []) {
        const got = await question(id);
        assert.equal(got, want, `ask ${id} question`);
        const links = await mentions(key, id);
        for (const ref of mentioned) assert.ok(links.includes(ref), `ask ${id} mentions ${JSON.stringify(links)}, want ${ref}`);
        for (const ref of absent) assert.ok(!links.includes(ref), `ask ${id} still mentions ${ref}: ${JSON.stringify(links)}`);
      }
      async function snapshot(key: string) {
        return {
          asks: await api("GET", `/api/v1/issues/${key}/asks?state=all`),
          artifacts: await api("GET", `/api/v1/issues/${key}/artifacts?include_deleted=true`),
          comments: await api("GET", `/api/v1/issues/${key}/comments`),
        };
      }
      const versions = (held: { artifacts: { versions?: unknown[] }[] }) =>
        held.artifacts.reduce((total, artifact) => total + (artifact.versions?.length ?? 0), 0);
      // args, then args with --dry-run: each exits nonzero, matches every refusal, and leaves the
      // issue's asks, artifacts (versions included) and comments as they were.
      async function refusedUnchanged(key: string, args: string[], refusals: RegExp[] = [], root = C) {
        const before = await snapshot(key);
        const outputs: string[] = [];
        for (const dryRun of [[], ["--dry-run"]]) {
          const result = await cli(root, ...args, ...dryRun);
          const output = result.out + result.err;
          outputs.push(`[${dryRun.length > 0 ? "dry-run" : "call"} exit ${result.exit}] ${output.trim().slice(0, 900)}`);
          assert.notEqual(result.exit, 0, `${args.join(" ")} ${dryRun.join(" ")} exited 0: ${output}`);
          for (const refusal of refusals) assert.match(output, refusal);
          assert.deepEqual(await snapshot(key), before, `${args.join(" ")} ${dryRun.join(" ")} changed the issue`);
        }
        return outputs.join(" || ");
      }
      async function issue(title: string): Promise<Fixture> {
        const { key } = await api("POST", "/api/v1/issues", {
          project: "TESTER",
          title,
          force: true,
          spec: "# Fixture\n\nInspect the two buoys.\n",
        });
        assert.match(key, /^TESTER-\d+$/);
        await api("PATCH", `/api/v1/issues/${key}`, { status: "in_progress" });
        for (const name of ["chart.md", "tide.md"]) {
          await api("POST", `/api/v1/issues/${key}/artifacts`, {
            name,
            content: `# ${name}\n\nThe inlet is east of the pier.\n`,
          });
        }
        return {
          key: key as string,
          chart: `dispatch://${key}/artifact/chart-md`,
          tide: `dispatch://${key}/artifact/tide-md`,
          line: (name: string, version = 1) =>
            `![${name}.png](dispatch://${key}/artifact/${name}-png@v${version})`,
        };
      }
      // The three ask writes whose GET /api/v2 entries list the query key dry_run, and the ask
      // preflight routes the index lists (none on either server).
      async function dryRunRoutes() {
        const reply = await fetch(`${stack.url}/api/v2`, { headers: { "X-Dispatch-User": person } });
        const items: { method?: string; path?: string; query?: string[] | null }[] = reply.ok
          ? ((await reply.json()).items ?? [])
          : [];
        const wanted = [
          ["POST", "/api/v2/issues/{key}/asks"],
          ["POST", "/api/v2/artifacts/{id}/asks"],
          ["PATCH", "/api/v2/asks/{id}"],
        ];
        return {
          status: reply.status,
          routes_read: items.length,
          listed: wanted
            .filter(([method, path]) =>
              items.some((item) => item.path === path && item.method === method && (item.query ?? []).includes("dry_run")),
            )
            .map(([method, path]) => `${method} ${path}`),
          preflights: items.filter((item) => (item.path ?? "").includes("/asks") && (item.path ?? "").endsWith("/preflight")).length,
        };
      }
      async function serverIdentity(wantNew: boolean) {
        const seen = await dryRunRoutes();
        assert.equal(seen.preflights, 0, `the index lists an ask preflight route: ${JSON.stringify(seen)}`);
        if (wantNew) assert.equal(seen.listed.length, 3, JSON.stringify(seen));
        else assert.equal(seen.listed.length, 0, JSON.stringify(seen));
        // An empty list counts only if the route list was read: a previous server answers it.
        assert.ok(seen.routes_read > 0 || seen.status === 404, `the route list was not read: ${JSON.stringify(seen)}`);
        return JSON.stringify(seen);
      }
      // A :::ask block in the issue's spec, and the ask Dispatch opens for it.
      async function blockAsk(key: string) {
        const markdown = `:::ask{#route-choice urgency="med" multiple="false"}\n${W1}\n\n- Ridge\n:::`;
        const ops = JSON.stringify([{ op: "insert", after: "end", markdown }]);
        const made = await cli(C, "doc-edit", "--issue", key, "--artifact", "spec", "--ops-json", ops);
        if (made.exit !== 0) await good(P, "doc-edit", "--issue", key, "--artifact", "spec", "--ops-json", ops);
        for (let tries = 0; tries < 60; tries++) {
          const rows: { id: string; block_id?: string | null }[] = await api("GET", `/api/v1/issues/${key}/asks?state=all`);
          const found = rows.find((candidate) => candidate.block_id === "route-choice");
          if (found) return found.id;
          await Bun.sleep(250);
        }
        throw new Error("the spec's :::ask block opened no ask");
      }
      async function blockText(key: string) {
        const out = await good(C, "doc-read", "--issue", key, "--artifact", "spec");
        const lines = out.split("\n");
        const start = lines.findIndex((line) => line.startsWith(":::ask") && line.includes("route-choice"));
        assert.ok(start >= 0, `no route-choice block in the spec: ${out}`);
        const end = lines.findIndex((line, index) => index > start && line.trim() === ":::");
        return lines.slice(start, end < 0 ? undefined : end + 1).join("\n");
      }
      async function blockHasNoFooter(key: string, id: string, wording: string) {
        const asked = await question(id);
        assert.equal(asked, wording, "the block ask's question");
        const text = await blockText(key);
        assert.ok(text.includes(wording), `the block lacks the wording: ${text}`);
        assert.ok(!footer(asked) && !/Ref: dispatch:/.test(text), `a footer in the block: ${text}`);
        assert.ok(!text.includes("!["), `a picture paragraph in the block: ${text}`);
        return text;
      }
      async function prodIssue(title: string) {
        assert.ok(prod, "UNKNOWN: TESTER_PROD_B64 is not set");
        const fixture = await issue(title);
        await api("POST", `/api/v1/issues/${fixture.key}/artifacts`, {
          name: "verification.md",
          content: "# Verification\n\nThe device test.\n",
        });
        await api("POST", `/api/v1/issues/${fixture.key}/artifacts`, {
          name: "device-ask-finder.json",
          content: "{}\n",
        });
        const finder = `dispatch://${fixture.key}/artifact/device-ask-finder-json`;
        const local = (text: string) =>
          text
            .replaceAll(prod.verification, `dispatch://${fixture.key}/artifact/verification-md`)
            .replaceAll(prod.finder, finder);
        return { ...fixture, finder, local };
      }

      await api("POST", "/api/v1/projects", { key: "TESTER", name: "INFRA-10262 tester fixture" });
      await row(phase, "S0", "check", "the server is the one named: its v2 route list and the ask dry runs", () =>
        serverIdentity(!onPrevious)
      );

      await row(phase, "CTL-SNAP", "control", "the snapshot sees a new ask, a new picture artifact and a second version", async () => {
        const { key } = await issue("Snapshot control");
        const before = await snapshot(key);
        await open(C, "--issue", key, "--question", W1);
        const asked = await snapshot(key);
        assert.notDeepEqual(asked, before, "an opened ask left the snapshot equal");
        assert.equal(asked.asks.length, before.asks.length + 1);
        const uploader = onPrevious ? P : C;
        await open(uploader, "--issue", key, "--question", W2, "--image", north);
        const first = await snapshot(key);
        await open(uploader, "--issue", key, "--question", W3, "--image", north);
        const second = await snapshot(key);
        assert.equal(versions(first), versions(asked) + 1, "the first upload added no version the snapshot sees");
        assert.equal(versions(second), versions(first) + 1, "the second upload of the same name added no version the snapshot sees");
        return `asks ${before.asks.length}->${second.asks.length}, versions ${versions(asked)}->${versions(first)}->${versions(second)} (uploads by the ${who(uploader)})`;
      });

      const r1 = await issue("R1: keep the reference");
      let r1Ask = "";
      await row(phase, "R1-a", "check", "candidate CLI: ask --ref, then edit-ask --question-file keeps the reference", async () => {
        r1Ask = await open(C, "--issue", r1.key, "--question", W1, "--ref", r1.chart);
        await keeps(r1.key, r1Ask, `${W1}\n\nRef: ${r1.chart}`, [r1.chart]);
        await reword(C, r1Ask, W2);
        await keeps(r1.key, r1Ask, `${W2}\n\nRef: ${r1.chart}`, [r1.chart]);
        return await question(r1Ask);
      });
      let replayAsk = "";
      let replayKey = "";
      let replayFinder = "";
      await row(phase, "R1-b", "check", "replay of the INFRA-10262 repro: previous CLI opens the production wording with --ref and options, candidate CLI rewords with the production edit's wording", async () => {
        const fixture = await prodIssue("R1: replay the device ask");
        replayKey = fixture.key;
        replayFinder = fixture.finder;
        const wording = fixture.local(prod!.original.slice(0, -`\n\nRef: ${prod!.finder}`.length));
        replayAsk = await open(
          P,
          "--issue",
          fixture.key,
          "--question-file",
          await file("prod-original", wording),
          "--ref",
          fixture.finder,
          "--options-json",
          JSON.stringify(prod!.options)
        );
        await keeps(fixture.key, replayAsk, `${wording}\n\nRef: ${fixture.finder}`, [fixture.finder]);
        const edit1 = fixture.local(prod!.edit1);
        await reword(C, replayAsk, edit1);
        await keeps(fixture.key, replayAsk, `${edit1}\n\nRef: ${fixture.finder}`, [fixture.finder]);
        return `stored ${(await question(replayAsk)).length} units, ends ${JSON.stringify((await question(replayAsk)).slice(-80))}`;
      });
      if (onPrevious) {
        await row(phase, "R1-CTL", "control", "the previous CLI's reword on the previous server drops the reference (the INFRA-10262 bug): the R1 check fails", async () => {
          const id = await open(C, "--issue", r1.key, "--question", W1, "--ref", r1.chart);
          await reword(P, id, W2);
          return mustFail("keeps(reference)", () => keeps(r1.key, id, `${W2}\n\nRef: ${r1.chart}`, [r1.chart]));
        });
      } else {
        await row(phase, "R5-oldcli-reword", "check", "old CLI with new server: the previous CLI's reword of a candidate-CLI ask keeps the reference", async () => {
          const id = await open(C, "--issue", r1.key, "--question", W1, "--ref", r1.chart);
          await reword(P, id, W2);
          await keeps(r1.key, id, `${W2}\n\nRef: ${r1.chart}`, [r1.chart]);
          return await question(id);
        });
      }
      await row(phase, "R1-dry", "check", "edit-ask --question-file --dry-run writes nothing", async () => {
        const id = await open(C, "--issue", r1.key, "--question", W1, "--ref", r1.chart);
        const before = await snapshot(r1.key);
        await good(C, "edit-ask", "--ask", id, "--question-file", await file("dry", W3), "--dry-run");
        assert.deepEqual(await snapshot(r1.key), before);
        await keeps(r1.key, id, `${W1}\n\nRef: ${r1.chart}`, [r1.chart]);
      });

      await row(phase, "R2-ref-with-wording", "check", "edit-ask --question-file --ref replaces the reference", async () => {
        const fixture = await issue("R2: replace with wording");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        await reword(C, id, W2, "--ref", fixture.tide);
        await keeps(fixture.key, id, `${W2}\n\nRef: ${fixture.tide}`, [fixture.tide], [fixture.chart]);
        return await question(id);
      });
      await row(phase, "R2-ref-alone", "check", onPrevious ? "edit-ask --ref alone is refused before any write, call and --dry-run" : "edit-ask --ref alone replaces the reference; its --dry-run writes nothing", async () => {
        const fixture = await issue("R2: replace alone");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        if (onPrevious) {
          const said = await refusedUnchanged(fixture.key, ["edit-ask", "--ask", id, "--ref", fixture.tide], referenceNeedsWording);
          await keeps(fixture.key, id, `${W1}\n\nRef: ${fixture.chart}`, [fixture.chart]);
          return said;
        }
        const before = await snapshot(fixture.key);
        await good(C, "edit-ask", "--ask", id, "--ref", fixture.tide, "--dry-run");
        assert.deepEqual(await snapshot(fixture.key), before, "the dry run changed the issue");
        await good(C, "edit-ask", "--ask", id, "--ref", fixture.tide);
        await keeps(fixture.key, id, `${W1}\n\nRef: ${fixture.tide}`, [fixture.tide], [fixture.chart]);
        return await question(id);
      });
      await row(phase, "R2-clear-with-wording", "check", "edit-ask --question-file --clear-ref removes the reference (and its mention: the mention check's negative control)", async () => {
        const fixture = await issue("R2: clear with wording");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        await reword(C, id, W2, "--clear-ref");
        await keeps(fixture.key, id, W2, [], [fixture.chart]);
        return await question(id);
      });
      await row(phase, "R2-clear-alone", "check", onPrevious ? "edit-ask --clear-ref alone is refused before any write, call and --dry-run" : "edit-ask --clear-ref alone removes the reference", async () => {
        const fixture = await issue("R2: clear alone");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        if (onPrevious) {
          const said = await refusedUnchanged(fixture.key, ["edit-ask", "--ask", id, "--clear-ref"], referenceNeedsWording);
          await keeps(fixture.key, id, `${W1}\n\nRef: ${fixture.chart}`, [fixture.chart]);
          return said;
        }
        await good(C, "edit-ask", "--ask", id, "--clear-ref");
        await keeps(fixture.key, id, W1, [], [fixture.chart]);
        return await question(id);
      });
      await row(phase, "R2-both", "check", "edit-ask --ref with --clear-ref is refused before any write", async () => {
        const fixture = await issue("R2: both");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        return refusedUnchanged(fixture.key, ["edit-ask", "--ask", id, "--ref", fixture.tide, "--clear-ref"]);
      });

      await row(phase, "R3-1000-ref", "check", onPrevious ? "a 1,000-unit question with --ref is refused with the footer counted, before any write, call and --dry-run" : "a 1,000-unit question with --ref opens with its footer; its --dry-run passes and writes nothing", async () => {
        const fixture = await issue("R3: 1,000 units and a reference");
        const args = ["ask", "--issue", fixture.key, "--question", q1000, "--ref", fixture.chart];
        if (onPrevious) return refusedUnchanged(fixture.key, args, [/CAP_EXCEEDED/, /counts an attached reference/]);
        const before = await snapshot(fixture.key);
        await good(C, ...args, "--dry-run");
        assert.deepEqual(await snapshot(fixture.key), before, "the dry run changed the issue");
        const id = await open(C, ...args.slice(1));
        await keeps(fixture.key, id, `${q1000}\n\nRef: ${fixture.chart}`, [fixture.chart]);
        return `stored ${(await question(id)).length} units`;
      });
      await row(phase, "R3-CTL-noref", "control", "the same 1,000-unit question without --ref opens: the limit itself takes 1,000 units", async () => {
        const fixture = await issue("R3: 1,000 units alone");
        const id = await open(C, "--issue", fixture.key, "--question", q1000);
        assert.equal(await question(id), q1000);
      });
      await row(phase, "R3-1001", "control", "a 1,001-unit question is refused before any request (also with no server listening), call and --dry-run", async () => {
        const fixture = await issue("R3: 1,001 units");
        const args = ["ask", "--issue", fixture.key, "--question", q1001, "--ref", fixture.chart];
        const said = await refusedUnchanged(fixture.key, args, [/1001 UTF-16 units/]);
        const offline = await cliAt("http://127.0.0.1:9", C, ...args);
        assert.notEqual(offline.exit, 0);
        assert.match(offline.out + offline.err, /1001 UTF-16 units/);
        return `${said} || [no server] ${(offline.out + offline.err).trim().slice(0, 300)}`;
      });
      await row(phase, "R3-1000-ref-image", "check", onPrevious ? "a 1,000-unit question with --ref and --image is refused before any upload, call and --dry-run" : "a 1,000-unit question with --ref and --image opens with one picture version", async () => {
        const fixture = await issue("R3: 1,000 units, a reference and a picture");
        const args = ["ask", "--issue", fixture.key, "--question", q1000, "--ref", fixture.chart, "--image", north];
        if (onPrevious) return refusedUnchanged(fixture.key, args, askPictureRefusal);
        const before = await snapshot(fixture.key);
        const id = await open(C, ...args.slice(1));
        await keeps(fixture.key, id, `${q1000}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}`, [fixture.chart]);
        assert.equal(versions(await snapshot(fixture.key)), versions(before) + 1);
      });
      await row(phase, "R3-edit-1000", onPrevious ? "behaviour" : "check", "edit-ask --question-file with a 1,000-unit wording on an ask with a reference", async () => {
        const fixture = await issue("R3: reword to 1,000 units");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        const before = await snapshot(fixture.key);
        const result = await cli(C, "edit-ask", "--ask", id, "--question-file", await file("long", q1000));
        if (result.exit === 0) {
          await keeps(fixture.key, id, `${q1000}\n\nRef: ${fixture.chart}`, [fixture.chart]);
          return "edited; the reference is kept";
        }
        assert.ok(onPrevious, `the candidate server refused: ${result.out}${result.err}`);
        assert.deepEqual(await snapshot(fixture.key), before, "a refused edit changed the issue");
        return `refused, nothing changed: ${(result.out + result.err).trim().slice(0, 400)}`;
      });

      await row(phase, "R4-1001-image", "check", "a 1,001-unit question with --image is refused before any upload, call and --dry-run", async () => {
        const fixture = await issue("R4: 1,001 units and a picture");
        return refusedUnchanged(fixture.key, ["ask", "--issue", fixture.key, "--question", q1001, "--image", north], [/1001 UTF-16 units/]);
      });
      await row(phase, "R4-server-refusal-image", "check", "an ask the server refuses (repeated labels) with --image leaves no picture, call and --dry-run", async () => {
        const fixture = await issue("R4: refused labels and a picture");
        return refusedUnchanged(
          fixture.key,
          ["ask", "--issue", fixture.key, "--question", W1, "--option", "Yes", "--option", "Yes", "--image", north],
          onPrevious ? askPictureRefusal : []
        );
      });
      await row(phase, "R4-options-9", "check", "nine options (with and without --image) get the schema's problem before any request", async () => {
        const fixture = await issue("R4: nine options");
        const said: string[] = [];
        for (const extra of [[], ["--image", north]]) {
          const args = ["ask", "--issue", fixture.key, "--question", W1, "--options-json", nineOptions, ...extra];
          said.push(await refusedUnchanged(fixture.key, args, [/8/]));
          const offline = await cliAt("http://127.0.0.1:9", C, ...args);
          assert.notEqual(offline.exit, 0);
          assert.match(offline.out + offline.err, /8/);
          assert.doesNotMatch(offline.out + offline.err, /ECONNREFUSED|Unable to connect|fetch failed|connection/i);
          said.push(`[no server] ${(offline.out + offline.err).trim().slice(0, 400)}`);
        }
        return said.join(" || ");
      });
      await row(phase, "R4-blank-ask", "check", "ask --image good --image <single space> is refused before any upload, call and --dry-run", async () => {
        const fixture = await issue("R4: a blank picture name");
        return refusedUnchanged(fixture.key, ["ask", "--issue", fixture.key, "--question", W1, "--image", north, "--image", blank], blankName);
      });
      await row(phase, "R4-blank-alone", "check", "ask --image <single space> alone is refused before any upload, call and --dry-run", async () => {
        const fixture = await issue("R4: a blank picture name alone");
        return refusedUnchanged(fixture.key, ["ask", "--issue", fixture.key, "--question", W1, "--image", blank], blankName);
      });
      await row(phase, "R4-blank-edit", "check", "edit-ask --question-file --image good --image <single space> is refused before any upload, call and --dry-run", async () => {
        const fixture = await issue("R4: a blank picture name in an edit");
        const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart);
        const said = await refusedUnchanged(
          fixture.key,
          ["edit-ask", "--ask", id, "--question-file", await file("blank", W2), "--image", north, "--image", blank],
          blankName
        );
        await keeps(fixture.key, id, `${W1}\n\nRef: ${fixture.chart}`, [fixture.chart]);
        return said;
      });
      await row(phase, "R4-blank-comment", "check", "comment --image good --image <single space> is refused before any upload, call and --dry-run", async () => {
        const fixture = await issue("R4: a blank picture name in a comment");
        return refusedUnchanged(fixture.key, ["comment", "--issue", fixture.key, "--body", "Two buoys.", "--image", north, "--image", blank], blankName);
      });

      // The new refusal on the previous server; the same calls on the candidate server are its
      // behaviour rows.
      await row(phase, "NR-ask-image", onPrevious ? "check" : "behaviour", onPrevious ? "ask --image is refused before any upload, call and --dry-run; the same ask without --image opens" : "ask --image opens with one picture version; its --dry-run writes nothing", async () => {
        const fixture = await issue("NR: ask with a picture");
        const args = ["ask", "--issue", fixture.key, "--question", W1, "--ref", fixture.chart, "--image", north];
        if (onPrevious) {
          const said = await refusedUnchanged(fixture.key, args, askPictureRefusal);
          const before = await snapshot(fixture.key);
          await open(C, ...args.slice(1, -2));
          const after = await snapshot(fixture.key);
          assert.equal(after.asks.length, before.asks.length + 1);
          assert.equal(versions(after), versions(before));
          return said;
        }
        const before = await snapshot(fixture.key);
        await good(C, ...args, "--dry-run");
        assert.deepEqual(await snapshot(fixture.key), before, "the dry run changed the issue");
        const id = await open(C, ...args.slice(1));
        await keeps(fixture.key, id, `${W1}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}`, [fixture.chart]);
        assert.equal(versions(await snapshot(fixture.key)), versions(before) + 1);
      });
      async function pictured(title: string) {
        const fixture = await issue(title);
        const id = await open(onPrevious ? P : C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart, "--image", north);
        await keeps(fixture.key, id, `${W1}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}`, [fixture.chart]);
        return { ...fixture, id };
      }
      await row(phase, "NR-edit-image-wording", onPrevious ? "check" : "behaviour", onPrevious ? "edit-ask --question-file --image is refused before any upload, call and --dry-run" : "edit-ask --question-file --image replaces the picture and keeps the reference", async () => {
        const fixture = await pictured("NR: reword and replace the picture");
        const args = ["edit-ask", "--ask", fixture.id, "--question-file", await file("nr", W2), "--image", south];
        if (onPrevious) return refusedUnchanged(fixture.key, args, editPictureRefusal);
        await good(C, ...args);
        await keeps(fixture.key, fixture.id, `${W2}\n\nRef: ${fixture.chart}\n\n${fixture.line("south-buoy")}`, [fixture.chart]);
      });
      await row(phase, "NR-clear-images-wording", onPrevious ? "check" : "behaviour", onPrevious ? "edit-ask --question-file --clear-images is refused before any write, call and --dry-run" : "edit-ask --question-file --clear-images removes the picture and keeps the reference", async () => {
        const fixture = await pictured("NR: reword and clear the picture");
        const args = ["edit-ask", "--ask", fixture.id, "--question-file", await file("nr", W2), "--clear-images"];
        if (onPrevious) return refusedUnchanged(fixture.key, args, editPictureRefusal);
        await good(C, ...args);
        await keeps(fixture.key, fixture.id, `${W2}\n\nRef: ${fixture.chart}`, [fixture.chart]);
      });
      await row(phase, "NR-image-alone", "behaviour", onPrevious ? "edit-ask --image with no new wording is refused before any upload (decision 5: a behaviour row)" : "edit-ask --image with no new wording replaces the picture", async () => {
        const fixture = await pictured("NR: replace the picture alone");
        const args = ["edit-ask", "--ask", fixture.id, "--image", south];
        if (onPrevious) return refusedUnchanged(fixture.key, args);
        await good(C, ...args);
        await keeps(fixture.key, fixture.id, `${W1}\n\nRef: ${fixture.chart}\n\n${fixture.line("south-buoy")}`, [fixture.chart]);
      });
      await row(phase, "NR-clear-images-alone", onPrevious ? "check" : "behaviour", onPrevious ? "edit-ask --clear-images with no new wording is refused before any write, call and --dry-run" : "edit-ask --clear-images with no new wording removes the picture", async () => {
        const fixture = await pictured("NR: clear the picture alone");
        const args = ["edit-ask", "--ask", fixture.id, "--clear-images"];
        if (onPrevious) return refusedUnchanged(fixture.key, args, editPictureRefusal);
        await good(C, ...args);
        await keeps(fixture.key, fixture.id, `${W1}\n\nRef: ${fixture.chart}`, [fixture.chart]);
      });

      // R5: rollout orders. Asks the previous server stores are reworded again after the upgrade.
      const legacy: { pictured?: Fixture & { id: string }; ref?: Fixture & { id: string }; block?: { key: string; id: string } } = {};
      if (onPrevious) {
        await row(phase, "R5-P-pictured", "check", "new CLI with old server: the previous CLI opens an ask with --ref and two pictures, the candidate CLI rewords it and keeps both", async () => {
          const fixture = await issue("R5: two pictures through the rollout");
          const id = await open(P, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart, "--image", north, "--image", south);
          await reword(C, id, W2);
          await keeps(fixture.key, id, `${W2}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}\n${fixture.line("south-buoy")}`, [fixture.chart]);
          legacy.pictured = { ...fixture, id };
          const refOnly = await issue("R5: a reference through the upgrade");
          const refId = await open(P, "--issue", refOnly.key, "--question", W1, "--ref", refOnly.chart);
          await keeps(refOnly.key, refId, `${W1}\n\nRef: ${refOnly.chart}`, [refOnly.chart]);
          legacy.ref = { ...refOnly, id: refId };
          return await question(id);
        });
      } else {
        await row(phase, "R5-C-P-pictured", "check", "old CLI with new server: the previous CLI opens an ask with --ref and two pictures and rewords it; both stay", async () => {
          const fixture = await issue("R5: the previous CLI alone");
          const id = await open(P, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart, "--image", north, "--image", south);
          await reword(P, id, W2);
          await keeps(fixture.key, id, `${W2}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}\n${fixture.line("south-buoy")}`, [fixture.chart]);
          return await question(id);
        });
        await row(phase, "R5-C-C-pictured-P-reword", "check", "old CLI with new server: the candidate CLI opens with --ref and a picture, the previous CLI rewords; both stay", async () => {
          const fixture = await issue("R5: candidate opens, previous rewords");
          const id = await open(C, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart, "--image", north);
          await reword(P, id, W2);
          await keeps(fixture.key, id, `${W2}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}`, [fixture.chart]);
          return await question(id);
        });
        await row(phase, "R5-C-P-C", "check", "the previous CLI opens with --ref and a picture on the new server, the candidate CLI rewords; both stay", async () => {
          const fixture = await issue("R5: previous opens, candidate rewords");
          const id = await open(P, "--issue", fixture.key, "--question", W1, "--ref", fixture.chart, "--image", north);
          await reword(C, id, W2);
          await keeps(fixture.key, id, `${W2}\n\nRef: ${fixture.chart}\n\n${fixture.line("north-buoy")}`, [fixture.chart]);
          return await question(id);
        });
      }
      await row(phase, "R5-block", "check", "a :::ask block reworded gets no rendered footer or pictures; --ref and --image on it, and --question with --ref, are refused (ASK_BLOCK_TEXT) in the call and --dry-run with nothing changed", async () => {
        const fixture = await issue("R5: a document ask block");
        const id = await blockAsk(fixture.key);
        const notes: string[] = [];
        for (const flags of [["--ref", fixture.chart], ["--image", north]]) {
          notes.push(await refusedUnchanged(fixture.key, ["edit-ask", "--ask", id, ...flags], [/ASK_BLOCK_TEXT/]));
        }
        // New wording with --ref: the call must be refused; its --dry-run is recorded as seen.
        const mixed = ["edit-ask", "--ask", id, "--question", W2, "--ref", fixture.chart, "--delete-count", "0"];
        const beforeMixed = await snapshot(fixture.key);
        const call = await cli(C, ...mixed);
        assert.notEqual(call.exit, 0, `${mixed.join(" ")} exited 0: ${call.out}${call.err}`);
        assert.match(call.out + call.err, /ASK_BLOCK_TEXT/);
        const dry = await cli(C, ...mixed, "--dry-run");
        assert.deepEqual(await snapshot(fixture.key), beforeMixed, "the mixed block edit changed the issue");
        // The dry run must refuse as the call does (ed1feff1).
        assert.notEqual(dry.exit, 0, `${mixed.join(" ")} --dry-run exited 0: ${dry.out}${dry.err}`);
        assert.match(dry.out + dry.err, /ASK_BLOCK_TEXT/);
        notes.push(`[mixed call exit ${call.exit}] ${(call.out + call.err).trim().slice(0, 300)} || [mixed dry-run exit ${dry.exit}] ${(dry.out + dry.err).trim().slice(0, 300)}`);
        await reword(C, id, W2);
        await blockHasNoFooter(fixture.key, id, W2);
        if (!onPrevious) {
          await reword(P, id, W3);
          await blockHasNoFooter(fixture.key, id, W3);
        }
        legacy.block = { key: fixture.key, id };
        return `${await blockText(fixture.key)} || ${notes.join(" || ")}`;
      });
      await row(phase, "CTL-FOOTER", "control", "the footer detector the block check uses finds the footer of a standalone ask", async () => {
        assert.ok(r1Ask, "UNKNOWN: R1-a opened no ask");
        const stored = await question(r1Ask);
        assert.ok(footer(stored), `the detector found no footer in ${JSON.stringify(stored)}`);
        return mustFail("blockHasNoFooter on a standalone ask with a footer", async () => {
          const asked = await question(r1Ask);
          assert.ok(!footer(asked), `a footer: ${asked}`);
        });
      });

      // Step 4: what a head-CLI reword of the production ask keeps. The production ask was opened
      // with --ref, lost its footer to the bug, then had the link typed into its wording.
      let prodHistory: { key: string; id: string; finder: string; current: string; edit1: string } | undefined;
      if (onPrevious) {
        await row(phase, "PROD-history", "behaviour", "replay of the production ask's history on the previous server, then a candidate-CLI reword: what it keeps", async () => {
          const fixture = await prodIssue("PROD: replay the device ask's history");
          const wording = fixture.local(prod!.original.slice(0, -`\n\nRef: ${prod!.finder}`.length));
          const id = await open(P, "--issue", fixture.key, "--question-file", await file("o", wording), "--ref", fixture.finder, "--options-json", JSON.stringify(prod!.options));
          const edit1 = fixture.local(prod!.edit1);
          await reword(P, id, edit1);
          await keeps(fixture.key, id, edit1, [], [fixture.finder]);
          const current = fixture.local(prod!.current);
          await reword(P, id, current);
          await keeps(fixture.key, id, current, [fixture.finder]);
          await reword(C, id, edit1);
          const kept = await question(id);
          const links = await mentions(fixture.key, id);
          prodHistory = { key: fixture.key, id, finder: fixture.finder, current, edit1 };
          await reword(P, id, current);
          return `after the candidate CLI's reword with wording that omits the link: question ${kept === edit1 ? "is exactly the new wording (nothing carried)" : JSON.stringify(kept.slice(-160))}; finder mentioned: ${links.includes(fixture.finder)}`;
        });
      } else {
        await row(phase, "PROD-current", "behaviour", "the production ask's current wording (link typed inline, no footer) opened by the candidate CLI: what its reword keeps", async () => {
          const fixture = await prodIssue("PROD: the device ask as it stands");
          const current = fixture.local(prod!.current);
          const id = await open(C, "--issue", fixture.key, "--question-file", await file("c", current), "--options-json", JSON.stringify(prod!.options));
          await keeps(fixture.key, id, current, [fixture.finder]);
          const edit1 = fixture.local(prod!.edit1);
          await reword(C, id, edit1);
          const kept = await question(id);
          const links = await mentions(fixture.key, id);
          return `question ${kept === edit1 ? "is exactly the new wording (nothing carried)" : JSON.stringify(kept.slice(-160))}; finder mentioned: ${links.includes(fixture.finder)}`;
        });
      }
      await row(phase, "PROD-answered", "check", "an answered ask (the production ask's state) refuses a candidate-CLI reword, call and --dry-run, with nothing changed", async () => {
        const fixture = await prodIssue("PROD: an answered ask");
        const current = fixture.local(prod!.current);
        const id = await open(C, "--issue", fixture.key, "--question-file", await file("a", current), "--options-json", JSON.stringify(prod!.options));
        const { ask } = await api("GET", `/api/v1/asks/${id}`);
        await api("POST", `/api/v1/asks/${id}/answer`, { selected: [], text: "Only two devices.", expected_edited_at: ask.edited_at ?? null });
        assert.equal((await api("GET", `/api/v1/asks/${id}`)).ask.state, "answered");
        const before = await snapshot(fixture.key);
        const result = await cli(C, "edit-ask", "--ask", id, "--question-file", await file("e", fixture.local(prod!.edit1)));
        assert.notEqual(result.exit, 0, `the reword of an answered ask exited 0: ${result.out}${result.err}`);
        assert.deepEqual(await snapshot(fixture.key), before, "the refused reword changed the issue");
        return `[call exit ${result.exit}] ${(result.out + result.err).trim().slice(0, 500)}`;
      });

      if (onPrevious) {
        await stack.upgrade(candidate);
        phase = "upgraded";
        console.log("UPGRADE", JSON.stringify({ from: previousSHA, to: candidateSHA }));
        await row(phase, "S0", "check", "after the upgrade the server lists the ask dry runs", () => serverIdentity(true));
        await row(phase, "R5-UP-legacy-pictured", "check", "after the upgrade: the candidate CLI, then the previous CLI, reword the previous server's pictured ask and keep both; --clear-images then keeps the reference", async () => {
          const held = legacy.pictured;
          assert.ok(held, "UNKNOWN: R5-P-pictured opened no ask");
          const pictures = `${held.line("north-buoy")}\n${held.line("south-buoy")}`;
          await reword(C, held.id, W3);
          await keeps(held.key, held.id, `${W3}\n\nRef: ${held.chart}\n\n${pictures}`, [held.chart]);
          await reword(P, held.id, W1);
          await keeps(held.key, held.id, `${W1}\n\nRef: ${held.chart}\n\n${pictures}`, [held.chart]);
          await good(C, "edit-ask", "--ask", held.id, "--clear-images");
          await keeps(held.key, held.id, `${W1}\n\nRef: ${held.chart}`, [held.chart]);
          return await question(held.id);
        });
        await row(phase, "R5-UP-legacy-ref", "check", "after the upgrade: the previous CLI rewords the previous server's ref ask and keeps it; candidate --ref alone then replaces it", async () => {
          const held = legacy.ref;
          assert.ok(held, "UNKNOWN: R5-P-pictured opened no ref ask");
          await reword(P, held.id, W2);
          await keeps(held.key, held.id, `${W2}\n\nRef: ${held.chart}`, [held.chart]);
          await good(C, "edit-ask", "--ask", held.id, "--ref", held.tide);
          await keeps(held.key, held.id, `${W2}\n\nRef: ${held.tide}`, [held.tide], [held.chart]);
          return await question(held.id);
        });
        await row(phase, "R5-UP-replay", "check", "after the upgrade: the previous CLI rewords the replayed INFRA-10262 ask with the production wording and keeps its reference", async () => {
          assert.ok(replayAsk && prod, "UNKNOWN: R1-b opened no ask");
          const local = (text: string) =>
            text.replaceAll(prod.verification, `dispatch://${replayKey}/artifact/verification-md`).replaceAll(prod.finder, replayFinder);
          // The production edit's wording cites the reference inline, so no footer is added; the
          // first wording does not, so the footer comes back.
          const cited = local(prod.edit2);
          await reword(P, replayAsk, cited);
          await keeps(replayKey, replayAsk, cited, [replayFinder]);
          const first = local(prod.original.slice(0, -`\n\nRef: ${prod.finder}`.length));
          await reword(P, replayAsk, first);
          await keeps(replayKey, replayAsk, `${first}\n\nRef: ${replayFinder}`, [replayFinder]);
          return `ends ${JSON.stringify((await question(replayAsk)).slice(-120))}`;
        });
        await row(phase, "R5-UP-block", "check", "after the upgrade: previous and candidate CLI rewords of the block ask get no footer", async () => {
          const held = legacy.block;
          assert.ok(held, "UNKNOWN: R5-block opened no ask");
          await reword(P, held.id, W3);
          await blockHasNoFooter(held.key, held.id, W3);
          await reword(C, held.id, W1);
          return await blockHasNoFooter(held.key, held.id, W1);
        });
        await row(phase, "R5-UP-prod-history", "behaviour", "after the upgrade: a candidate-CLI reword of the replayed production ask (link typed inline, no footer) keeps", async () => {
          assert.ok(prodHistory, "UNKNOWN: PROD-history opened no ask");
          await reword(C, prodHistory.id, prodHistory.edit1);
          const kept = await question(prodHistory.id);
          const links = await mentions(prodHistory.key, prodHistory.id);
          return `question ${kept === prodHistory.edit1 ? "is exactly the new wording (nothing carried)" : JSON.stringify(kept.slice(-200))}; finder mentioned: ${links.includes(prodHistory.finder)}`;
        });
      }
    } finally {
      await stack.stop();
    }
  }
} finally {
  const missing = expected.filter((key) => !ran.includes(key));
  const extra = ran.filter((key) => !expected.includes(key));
  console.log(
    "SUMMARY",
    JSON.stringify({ label, ran: ran.length, expected: expected.length, failed, unknown_not_run: missing, unexpected: extra })
  );
  await rm(work, { recursive: true, force: true });
}
assert.deepEqual(failed, [], "some rows failed");
