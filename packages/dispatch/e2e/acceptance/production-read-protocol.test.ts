import { expect, test } from "bun:test";
import { existsSync, lstatSync, mkdirSync, readdirSync, readFileSync, symlinkSync } from "node:fs";
import { join } from "node:path";
import { digest, fixture, sentSessions, slug } from "./production-read-shell.fixture";
import { fixtureRoute } from "./production-route.fixture";

const { origin: production } = fixtureRoute;

const protocol: [name: string, drive: () => Promise<void>][] = [];

protocol.push([
  "poll an unconfirmed send and collect its reply",
  async () => {
    const f = fixture();
    try {
      const request = await f.run("request", [], { FIXTURE_UNCONFIRMED_SEND: "1" });
      expect(request.status, request.stderr).toBe(3);
      expect(f.file("delivered")).toBe("yes");
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      const waited = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
      });
      expect(waited.status, waited.stderr).toBe(0);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
      expect(f.calls().map(({ command }) => command)).toEqual([
        "artifact",
        "send-to-agent",
        "doc-read",
      ]);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "grant one resend after a full empty wait, but not a transport failure",
  async () => {
    const f = fixture();
    try {
      expect((await f.run("request", [], { FIXTURE_DROP_SEND: "1" })).status).toBe(3);
      expect(existsSync(join(f.directory, "delivered"))).toBe(false);
      const resend = ["--resend", join(f.directory, "scenario.json")];
      expect((await f.run("request", resend)).status).toBe(3);
      const transportError = await f.run("wait", [slug], { FIXTURE_ERROR_AT: "0" });
      expect(transportError.status, transportError.stderr).toBe(3);
      expect((await f.run("request", resend)).status).toBe(3);
      expect(sentSessions(f.calls())).toHaveLength(1);

      const unanswered = await f.run("wait", [slug], { FIXTURE_POLL_COST: "20000" });
      expect(unanswered).toMatchObject({
        status: 3,
        elapsed: 900_000,
        stderr: "UNKNOWN: the controller did not answer",
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
      expect(await f.run("request", resend)).toMatchObject({ status: 0, stdout: slug });
      expect((await f.run("request", resend)).status).toBe(3);
      expect(sentSessions(f.calls())).toHaveLength(2);
      expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
      expect(
        await f.run("wait", [slug], {
          FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
        })
      ).toMatchObject({ status: 0 });
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "refuse to poll or send after unconfirmed SQL publication",
  async () => {
    const f = fixture();
    try {
      const request = await f.run("request", [], { FIXTURE_UNCONFIRMED_UPLOAD: "1" });
      expect(request).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("did not confirm version 1"),
      });
      expect(await f.run("wait", [slug])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("publication was not confirmed"),
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(f.calls().map(({ command }) => command)).toEqual(["artifact"]);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "consume a retryable receipt and collect the next attempt even after a lost send acknowledgement",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const ambiguous = await f.run("wait", [slug], {
        FIXTURE_UNCONFIRMED_SEND: "1",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"statement_timeout"}}',
      });
      expect(ambiguous.status, ambiguous.stderr).toBe(3);
      expect(f.file("delivered")).toBe("yes");
      const resumed = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: '{"2":{"psqlStatus":0,"retry":null}}',
      });
      expect(resumed.status, resumed.stderr).toBe(0);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
      expect(f.calls().map(({ command }) => command)).toEqual([
        "artifact",
        "send-to-agent",
        "doc-read",
        "artifact",
        "send-to-agent",
        "doc-read",
      ]);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "spend the one manual resend on the same attempt and current controller",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const resendArgs = ["--resend", join(f.directory, "scenario.json")];
      const premature = await f.run("request", resendArgs);
      expect(premature.status, premature.stderr).toBe(3);
      expect(premature.stderr).toContain("no unanswered wait");
      const waited = await f.run("wait", [slug], { FIXTURE_POLL_COST: "15000" });
      expect(waited).toEqual({
        status: 3,
        stdout: "",
        stderr: "UNKNOWN: the controller did not answer",
        elapsed: 900_000,
      });
      const polls = f.calls().filter(({ command }) => command === "doc-read");
      expect(polls.length).toBeGreaterThan(1);
      expect(polls.at(0)?.at).toBe(0);
      expect(polls.at(-1)?.at).toBe(880_000);
      expect(sentSessions(f.calls())).toEqual(["ses_fixture_current"]);
      f.setHolder("ses_fixture_replacement");
      const resent = await f.run("request", resendArgs);
      expect(resent.status, resent.stderr).toBe(0);
      expect(resent.stdout).toBe(slug);
      expect(sentSessions(f.calls())).toEqual(["ses_fixture_current", "ses_fixture_replacement"]);
      expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
      expect(await f.run("request", resendArgs)).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("resend has already been used"),
      });
      const finished = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":0,"retry":null}}',
      });
      expect(finished.status, finished.stderr).toBe(0);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
      expect(sentSessions(f.calls())).toHaveLength(2);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "consume only the two retryable errors and cap fresh reads at three",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const failed = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS: JSON.stringify({
          1: { psqlStatus: 2, retry: "connection_limit" },
          2: { psqlStatus: 3, retry: "statement_timeout" },
          3: { psqlStatus: 2, retry: "connection_limit" },
          4: { psqlStatus: 3, retry: "statement_timeout" },
        }),
      });
      expect(failed.status, failed.stderr).toBe(3);
      expect(failed.stderr).toContain("psql did not succeed (exit 3)");
      const uploads = f.calls().filter(({ command }) => command === "artifact");
      expect(uploads).toHaveLength(4);
      expect(sentSessions(f.calls())).toEqual(Array(4).fill("ses_fixture_current"));
      expect(uploads[1].at).toBeGreaterThanOrEqual(30_000);
      const polls = f.calls().filter(({ command }) => command === "doc-read");
      expect(uploads[3].at - polls[2].at).toBeGreaterThanOrEqual(30_000);
      const sql = f.file("doc-updates-read.sql");
      expect(new Set(uploads.map(({ publishedRef }) => publishedRef)).size).toBe(uploads.length);
      for (const { args, publishedRef } of uploads) {
        expect(publishedRef).toBeDefined();
        const summary = args[args.indexOf("--summary") + 1];
        expect(summary).toContain(digest(sql));
        expect(summary).toContain(production);
        expect(readFileSync(args[args.indexOf("--path") + 1], "utf8")).toBe(sql);
      }
      const saved = JSON.parse(f.file(`${slug}.receipt.json`));
      expect(saved).toMatchObject({
        attempt: 4,
        receipt: {
          requestRef: uploads.at(-1)?.publishedRef,
          sqlSha256: digest(sql),
          psqlStatus: 3,
          retry: "statement_timeout",
        },
      });
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(sentSessions(f.calls())).toHaveLength(4);
    } finally {
      f.close();
    }
  },
]);

for (const [name, override, reason] of [
  [
    "a non-retryable receipt",
    { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":null}}' },
    "psql did not succeed (exit 2)",
  ],
  [
    "a transport refusal",
    { FIXTURE_ERROR_AT: "0" },
    "could not read the specified output artifact",
  ],
  [
    "a receipt for the wrong SQL",
    { FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"connection_limit","sqlSha256":"wrong"}}' },
    "does not refer to the requested query",
  ],
] as const) {
  protocol.push([
    `${name} does not permit resend or a new SQL attempt`,
    async () => {
      const f = fixture();
      try {
        const requested = await f.run("request");
        expect(requested.status, requested.stderr).toBe(0);
        const failed = await f.run("wait", [slug], override);
        expect(failed.status, failed.stderr).toBe(3);
        expect(failed.stderr).toContain(reason);
        expect(failed.stderr).not.toContain("private-sentinel");
        expect(await f.run("request", ["--resend"])).toMatchObject({
          status: 3,
          stderr: expect.stringContaining("no unanswered wait"),
        });
        expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
        expect(sentSessions(f.calls())).toHaveLength(1);
      } finally {
        f.close();
      }
    },
  ]);
}

protocol.push([
  "defer a retry when the invocation cannot fit it",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const late = await f.run("wait", [slug], {
        FIXTURE_POLL_COST: "22000",
        FIXTURE_RECEIPTS: '{"1":{"psqlStatus":2,"retry":"connection_limit","availableAt":864000}}',
      });
      expect(late.status, late.stderr).toBe(3);
      expect(late.stderr).toContain("not enough time to retry connection_limit");
      expect(late.elapsed).toBeLessThanOrEqual(900_000);
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
      const second = await f.run("wait", [slug], {
        FIXTURE_RECEIPTS:
          '{"1":{"psqlStatus":2,"retry":"connection_limit"},"2":{"psqlStatus":0,"retry":null}}',
      });
      expect(second.status, second.stderr).toBe(0);
      expect(sentSessions(f.calls())).toHaveLength(2);
      expect(f.file(`${slug}.stdout`)).toBe("fixture stdout bytes\n");
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "respect the deadline even in a slow transport call without granting resend",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const start = performance.now();
      const result = await f.run("wait", [slug], {
        FIXTURE_POLL_COST: "894000",
        FIXTURE_STALL_AT: "899000",
      });
      expect(performance.now() - start).toBeLessThan(6_000);
      expect(result).toEqual({
        status: 3,
        stdout: "",
        stderr: "UNKNOWN: could not complete the coordination Dispatch command",
        elapsed: 899_000,
      });
      expect(
        f
          .calls()
          .filter(({ command }) => command === "doc-read")
          .map(({ at }) => at)
      ).toEqual([0, 899_000]);
      expect(await f.run("request", ["--resend"])).toMatchObject({
        status: 3,
        stderr: expect.stringContaining("no unanswered wait"),
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "recover the verified result after a 4096-byte file size limit",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const name = requested.stdout;
      const output = "0123456789".repeat(3_600);
      const reply = {
        FIXTURE_RECEIPTS: JSON.stringify({ 1: { psqlStatus: 0, retry: null, stdout: output } }),
      };
      const limited = await f.run("wait", [name], { ...reply, FIXTURE_LIMIT_FILE_SIZE: "1" });
      expect(limited.status, limited.stderr).toBe(3);
      const outputPath = join(f.directory, `${name}.stdout`);
      const exposedPartial = existsSync(outputPath);
      expect(existsSync(join(f.directory, `${name}.receipt.json`))).toBe(false);
      if (!exposedPartial) f.put(`${name}.stdout`, output.slice(0, 4_096));
      expect(f.file(`${name}.stdout`)).toBe(output.slice(0, 4_096));
      const recovered = await f.run("wait", [name], reply);
      expect(recovered.status, recovered.stderr).toBe(0);
      expect(exposedPartial).toBe(false);
      const full = readFileSync(outputPath);
      expect(full.equals(Buffer.from(output))).toBe(true);
      expect(JSON.parse(f.file(`${name}.receipt.json`)).receipt).toMatchObject({
        stdoutBytes: full.length,
        stdoutSha256: digest(full),
      });
      expect(sentSessions(f.calls())).toHaveLength(1);
      expect(f.calls().filter(({ command }) => command === "artifact")).toHaveLength(1);
    } finally {
      f.close();
    }
  },
]);

protocol.push([
  "remove only this run's stale capture files after a kill before rename",
  async () => {
    const f = fixture();
    try {
      const requested = await f.run("request");
      expect(requested.status, requested.stderr).toBe(0);
      const name = requested.stdout;
      const output = "fixture verified stdout\n".repeat(1_500);
      const reply = {
        FIXTURE_RECEIPTS: JSON.stringify({ 1: { psqlStatus: 0, retry: null, stdout: output } }),
      };
      const child = f.start("wait", [name], { ...reply, FIXTURE_PAUSE_CAPTURE_RENAME: "1" });
      const pipe = child.stdout.getReader();
      try {
        const ready = await pipe.read();
        expect(new TextDecoder().decode(ready.value)).toBe("fixture capture synced\n");
      } finally {
        pipe.releaseLock();
        child.kill("SIGKILL");
        await child.exited;
      }
      expect(child.signalCode).toBe("SIGKILL");
      const orphans = readdirSync(f.directory).filter((entry) => entry.endsWith(".tmp"));
      expect(orphans).toHaveLength(1);
      const [orphan] = orphans;
      expect(orphan).toStartWith(`${name}.stdout.`);
      expect(lstatSync(join(f.directory, orphan)).mode & 0o777).toBe(0o600);
      expect(f.file(orphan)).toBe(output);
      expect(existsSync(join(f.directory, `${name}.stdout`))).toBe(false);

      const late = `${name}.receipt.json.${crypto.randomUUID()}.tmp`;
      const otherRun = `another-output.stdout.${crypto.randomUUID()}.tmp`;
      const similar = `${name}.stdout.not-a-uuid.tmp`;
      const directory = `${name}.stdout.${crypto.randomUUID()}.tmp`;
      const symlink = `${name}.receipt.json.${crypto.randomUUID()}.tmp`;
      f.put("symlink-target", "keep target");
      symlinkSync("symlink-target", join(f.directory, symlink));
      mkdirSync(join(f.directory, directory), { mode: 0o700 });
      f.put(otherRun, "keep another run");
      f.put(similar, "keep similar name");

      const recovered = await f.run("wait", [name], {
        ...reply,
        FIXTURE_ORPHAN_AT_LOOKUP: orphan,
        FIXTURE_ADD_CAPTURE_AT_LOOKUP: late,
      });
      expect(recovered.status, recovered.stderr).toBe(0);
      expect(f.file(`${name}.stdout`)).toBe(output);
      expect(JSON.parse(f.file(`${name}.receipt.json`)).receipt).toMatchObject({
        stdoutBytes: Buffer.byteLength(output),
        stdoutSha256: digest(output),
      });
      expect(f.file("orphan-at-lookup")).toBe("false");
      expect(existsSync(join(f.directory, late))).toBe(false);
      expect(
        readdirSync(f.directory)
          .filter((entry) => entry.endsWith(".tmp"))
          .sort()
      ).toEqual([otherRun, similar, directory, symlink].sort());
      expect(lstatSync(join(f.directory, symlink)).isSymbolicLink()).toBe(true);
      expect(f.file("symlink-target")).toBe("keep target");
      expect(f.file(otherRun)).toBe("keep another run");
      expect(f.file(similar)).toBe("keep similar name");
      expect(sentSessions(f.calls())).toHaveLength(1);
    } finally {
      f.close();
    }
  },
]);

test.each(protocol)("reader protocol: %s", async (_name, drive) => drive(), 45_000);
