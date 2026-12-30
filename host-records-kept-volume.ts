import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { type AddressInfo, connect, createServer, type Server } from "node:net";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import { DatabaseGate } from "./host-records-database-gate";
import type { Host } from "./host-records-host";
import { type Json, matching, Refusal, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const LATE_SAVE_MS = 8_000;

/** A directory of the kind node that outlives a pod, as a kept volume does. */
class KeptVolume {
  readonly path = `/host-records-kept/${randomUUID()}`;
  private readonly node: string;
  constructor() {
    const context = process.env.HOST_RECORDS_KUBE_CONTEXT;
    assert(context !== undefined && context.startsWith("kind-"), "The kept volume needs the driver's own kind cluster");
    this.node = `${context.slice("kind-".length)}-control-plane`;
    this.onTheNode(`mkdir -p ${this.path} && chown 1000:1000 ${this.path}`);
  }
  save(): void {
    this.onTheNode(`rm -rf ${this.path}.saved && cp -a ${this.path} ${this.path}.saved`);
  }
  /** Puts the volume back as it was at `save`, in the same directory. */
  putBack(): void {
    this.onTheNode(
      `find ${this.path} -mindepth 1 -delete && cp -a ${this.path}.saved/. ${this.path}/`
    );
  }
  remove(): void {
    this.onTheNode(`rm -rf ${this.path} ${this.path}.saved`);
  }
  /** Whether the copy that `save` made holds `words`. */
  saved(words: string): boolean {
    return this.onTheNode(`grep -rlF -- ${words} ${this.path}.saved || true`).trim() !== "";
  }
  /** Replaces `words` by `others` in the conversation, and cuts it inside the first line that this changes if `isTorn`. */
  rewrite(session: string, words: string, others: string, isTorn: boolean): void {
    const file = this.onTheNode(
      `find ${this.path}/projects -name ${session}.jsonl | head -n 1`
    ).trim();
    const lines = this.onTheNode(`cat ${file}`).split("\n");
    const first = lines.findIndex((line) => line.includes(words));
    assert(first >= 0, "The conversation on the volume does not hold the words to replace");
    const changed = lines.map((line) => line.replaceAll(words, others));
    const torn = changed[first]!;
    const text = isTorn
      ? [...changed.slice(0, first), torn.slice(0, Math.floor(torn.length / 2))].join("\n")
      : changed.join("\n");
    this.onTheNode(`cat > ${file}`, text);
  }
  /** Copies the longest row without a uuid onto the end of the conversation until it has `bytes`. */
  grow(session: string, bytes: number): { readonly row: string; readonly copies: number } {
    const file = this.onTheNode(
      `find ${this.path}/projects -name ${session}.jsonl | head -n 1`
    ).trim();
    const held = this.onTheNode(`cat ${file}`);
    const [row] = held
      .split("\n")
      .filter((line) => line !== "" && JSON.parse(line).uuid === undefined)
      .sort((left, right) => right.length - left.length);
    assert(row !== undefined && held.endsWith("\n"), "The conversation has no whole row to copy");
    const copies = Math.ceil((bytes - held.length) / (Buffer.byteLength(row) + 1));
    this.onTheNode(`cat >> ${file}`, `${row}\n`.repeat(copies));
    return { row, copies };
  }
  private onTheNode(command: string, input?: string): string {
    const argv = ["exec", ...(input === undefined ? [] : ["-i"]), this.node, "sh", "-c", command];
    const { status, stderr, stdout } = spawnSync("docker", argv, {
      encoding: "utf8",
      timeout: 60_000,
      maxBuffer: 256 * 1024 * 1024,
      input,
    });
    assert.equal(status, 0, `The node refused ${command}: ${stderr}`);
    return stdout;
  }
}

const note: { unasked?: string } = {};

/** Asks the launcher whether the line of `words` is saved, or nothing of a launcher that answers no such question. */
async function receipt(host: Host, words: string): Promise<Json | undefined> {
  const requested = await host
    .socket("keeper", { operation: "capability", sessionId: host.id, requestId: randomUUID() })
    .catch((error: unknown) => {
      note.unasked = String(error);
      return undefined;
    });
  if (requested === undefined) return undefined;
  assert.equal(requested.kind, "ready", `The launcher is not ready: ${requested.reason}`);
  let startByte = 0;
  for (const line of (await host.file("transcript")).split(/(?<=\n)/)) {
    const bytes = Buffer.from(line);
    if (matching(line, host.id, words).length === 1) {
      const binding = { sessionId: host.id, journalId: host.id };
      return host.socket("keeper", {
        sessionId: host.id,
        requestId: randomUUID(),
        rows: [
          {
            binding,
            journal: { journalId: host.id, incarnation: requested.incarnation },
            location: {
              kind: "bytes",
              fileId: requested.transcriptFile,
              startByte,
              endByteExclusive: startByte + bytes.length,
              digest: createHash("sha256").update(bytes).digest("hex"),
            },
          },
        ],
      });
    }
    startByte += bytes.length;
  }
  throw new Refusal("The pod's own file does not hold the line whose receipt is asked for");
}

const SHORTER = `
const fs = require("node:fs");
const [, projects, session] = process.argv;
const path = fs
  .readdirSync(projects)
  .map((name) => projects + "/" + name + "/" + session + ".jsonl")
  .find((each) => fs.existsSync(each));
const lines = fs.readFileSync(path, "utf8").split("\\n");
let at = -1;
for (const [index, line] of lines.entries()) {
  if (line === "") continue;
  if (JSON.parse(line).uuid === undefined && (at < 0 || line.length > lines[at].length)) at = index;
}
if (at < 0) throw new Error("no line without a uuid");
const [gone] = lines.splice(at, 1);
fs.writeFileSync(path, lines.join("\\n"));
process.stdout.write(
  JSON.stringify({
    type: JSON.parse(gone).type,
    bytes: Buffer.byteLength(gone),
    digest: require("node:crypto").createHash("sha256").update(gone).digest("hex"),
  })
);
`;

/**
 * A line that the launcher confirmed as saved comes back when its node goes before the kept volume has it.
 * - `ahead`: the volume was ahead of the saved conversation once.
 * - `rewritten`: the conversation was rewritten shorter once, before the volume's older state.
 * - `before-the-rewrite`: the volume's older state is the one before the conversation was rewritten shorter.
 * - `torn`: two rewrites are not saved. The volume comes back cut inside a line, and later as it was between them.
 *   The pod between the two is killed before it saves anything, or `torn-and-saved` after it did.
 * - `unsaved-rewrite`: the volume stays, and only its file holds the rewrite and the third line.
 */
export async function keptVolume(
  scenarios: Scenarios,
  unused: Host,
  before: "ahead" | "rewritten" | "before-the-rewrite" | "unsaved-rewrite" | "torn" | "torn-and-saved"
): Promise<void> {
  const { relay } = scenarios;
  const advertised = process.env.HOST_RECORDS_ADVERTISE_HOST;
  assert(advertised, "The kept volume needs an address of this machine for its database route");
  const volume = new KeptVolume();
  const gate = await DatabaseGate.open(
    new URL(readFileSync(scenarios.rig.databaseFile, "utf8").trim())
  );
  const words: string[] = [];
  const counted = (raw: string, session: string): number[] =>
    words.map((each) => matching(raw, session, each).length);
  const taken = async (host: Host, name: string, where: "row" | "file"): Promise<void> => {
    const said = tag(`kept-${name}`);
    words.push(said);
    await relay.publish(host.id, said);
    const delivery = await relay.delivery(host.id, said);
    await until(
      `the ${where} of the conversation to hold ${name}`,
      async () => {
        const raw = where === "row" ? host.stored("transcript") : host.file("transcript");
        return matching(await raw, host.id, said).length === 1 ? true : undefined;
      },
      120_000
    );
    await relay.done(delivery);
    await Bun.sleep(LATE_SAVE_MS);
  };
  const seen = async (host: Host, step: string): Promise<Json> => {
    const row = await host.stored("transcript");
    const file = await host.file("transcript");
    const path = await host.sqlTranscriptPath();
    const [saved] = await host.sql(
      `select row_to_json(t) from (select mtime_ms from public.omp_session_files where path='${path}') t`
    );
    const result = {
      row: counted(row, host.id),
      file: counted(file, host.id),
      rowWritten: new Date(Number(saved?.mtime_ms)).toISOString(),
      emptyLinesInTheRow: row.trimEnd().split("\n").filter((line) => line.trim() === "").length,
      isSame: row === file,
      isFileTheStart: row.startsWith(file),
    };
    record(join(unused.dir, "kept-volume.jsonl"), { step, ...result });
    console.log(`LIST kept-volume ${JSON.stringify({ step, ...result })}`);
    return result;
  };
  const generation = (name: string, earlier?: Host): Host => {
    const host = scenarios.host(join(unused.dir, name), false, earlier?.id, earlier?.run);
    host.generation = earlier?.generation ?? 0;
    host.keptConfig = volume.path;
    return host;
  };
  const saves = async (host: Host): Promise<void> => {
    await taken(host, "c", "row");
    const answer = await receipt(host, words.at(-1)!);
    const kept = { receipt: answer ?? null, unasked: note.unasked };
    record(join(unused.dir, "kept-volume.jsonl"), kept);
    console.log(`LIST kept-volume ${JSON.stringify({ receipt: answer?.kind ?? null })}`);
    if (answer !== undefined)
      assert.equal(answer.kind, "committed", `The launcher did not confirm: ${answer.reason}`);
    const { row } = await seen(host, "confirmed");
    assert.deepEqual(row, [1, 1, 1], "The launcher did not save the conversation");
    await host.capture("confirmed");
    await host.kill(true);
  };
  const digest = (line: string): string => createHash("sha256").update(line).digest("hex");
  const shortened = async (host: Host): Promise<Json> => {
    const path = `${host.root}/config/projects`;
    const gone = JSON.parse(
      await host.kubectlWithin(
        30_000,
        "exec",
        host.pod!,
        "-c",
        "roles",
        "--",
        "node",
        "-e",
        SHORTER,
        path,
        host.id
      )
    );
    record(join(unused.dir, "kept-volume.jsonl"), { step: "rewritten", gone });
    await Bun.sleep(LATE_SAVE_MS);
    await seen(host, "rewritten-shorter");
    return gone;
  };
  let lastFile = async (): Promise<string> => "";
  const oneMore = async (earlier: Host): Promise<void> => {
    const last = generation("last", earlier);
    await last.start(true);
    await seen(last, "at-the-next-start");
    await taken(last, "d", "row");
    const { row, file } = await seen(last, "after-one-more-line");
    lastFile = () => last.file("transcript");
    await last.capture("ended");
    assert.deepEqual(
      { row, file },
      { row: words.map(() => 1), file: words.map(() => 1) },
      before === "unsaved-rewrite"
        ? "A line that only the kept volume held is gone after a start"
        : "A line that was saved is gone after a start on the older volume"
    );
  };
  try {
    let host = generation("first");
    if (before === "unsaved-rewrite") {
      host.sessionDatabase = { host: advertised, port: gate.port };
      await host.start(false);
      await taken(host, "a", "row");
      await taken(host, "b", "row");
      gate.close();
      const gone = await shortened(host);
      await taken(host, "c", "file");
      const { row, file } = await seen(host, "without-its-last-save");
      if (row[2] !== 0 || file[2] !== 1)
        throw new Refusal("The first generation did not end with a line that only its file holds");
      await host.capture("ended");
      await host.kill(true);
      await oneMore(host);
      assert(
        !(await lastFile()).split("\n").some((line) => digest(line) === gone.digest),
        "The row that the rewrite took out is back"
      );
      return;
    }
    if (before === "torn" || before === "torn-and-saved") {
      await host.start(false);
      await taken(host, "a", "row");
      const [a] = words;
      const answer = await receipt(host, a!);
      console.log(`LIST kept-volume ${JSON.stringify({ receipt: answer?.kind ?? null })}`);
      await seen(host, "confirmed");
      const path = await host.sqlTranscriptPath();
      const byteLength = async (): Promise<number> => {
        const [saved] = await host.sql(
          `select row_to_json(t) from (select byte_len from public.omp_session_files where path='${path}') t`
        );
        return Number(saved?.byte_len);
      };
      await host.capture("confirmed");
      await host.kill(true);
      const held = await byteLength();
      volume.rewrite(host.id, a!, tag("kept-first-rewrite"), false);
      volume.save();
      await Bun.sleep(2_000);
      volume.putBack();
      volume.rewrite(host.id, "kept-first-rewrite", "kept-second-rewrite", true);

      const second = generation("second", host);
      if (before === "torn") second.sessionDatabase = { host: advertised, port: gate.port };
      const starting = second.start(true);
      if (before === "torn") {
        await Promise.race([
          until(
            "the second launcher to take the session",
            async () => ((await byteLength()) !== held ? true : undefined),
            420_000
          ),
          starting,
        ]);
        gate.close();
      }
      await starting;
      if (before === "torn-and-saved") {
        const again = await receipt(second, a!);
        console.log(`LIST kept-volume ${JSON.stringify({ receipt: again?.kind ?? null })}`);
        await Bun.sleep(LATE_SAVE_MS);
      }
      const { row, file } = await seen(second, "at-the-start-on-the-torn-file");
      assert.deepEqual({ row, file }, { row: [1], file: [1] }, "The torn file won over the row");
      await second.capture("ended");
      await second.kill(true);
      volume.putBack();
      await oneMore(second);
      return;
    }
    if (before === "ahead") {
      host.sessionDatabase = { host: advertised, port: gate.port };
      await host.start(false);
      await taken(host, "a", "row");
      gate.close();
      await taken(host, "b", "file");
      const { row, file } = await seen(host, "without-its-last-save");
      if (row[1] !== 0 || file[1] !== 1)
        throw new Refusal("The first generation did not end with a line that only its file holds");
      await host.capture("ended");
      await host.kill(true);
      volume.save();
      host = generation("second", host);
      await host.start(true);
    } else {
      await host.start(false);
      await taken(host, "a", "row");
      if (before === "rewritten") await shortened(host);
      await taken(host, "b", "row");
      volume.save();
      if (before === "before-the-rewrite") await shortened(host);
    }
    await saves(host);
    if (!volume.saved(words[1]!) || volume.saved(words[2]!))
      throw new Refusal("The copy of the volume lacks the second line, or holds the third");
    volume.putBack();

    await oneMore(host);
  } finally {
    gate.close();
    volume.remove();
  }
}

/** A TCP route to PostgreSQL that passes at most `bytesPerSecond` of what a client sends, and counts it. */
async function slowRoute(target: URL, bytesPerSecond: number): Promise<{ server: Server; port: number }> {
  const server = createServer((near) => {
    const far = connect(Number(target.port || "5432"), target.hostname);
    let free = Date.now();
    near.on("data", async (chunk) => {
      far.write(chunk);
      free = Math.max(free, Date.now()) + (chunk.length / bytesPerSecond) * 1000;
      if (free - Date.now() < 5) return;
      near.pause();
      await Bun.sleep(free - Date.now());
      near.resume();
    });
    far.on("data", (chunk) => near.write(chunk));
    for (const socket of [near, far]) socket.on("error", () => {});
    near.on("close", () => far.destroy());
    far.on("close", () => near.destroy());
  });
  const listening = Promise.withResolvers<void>();
  server.once("error", listening.reject);
  server.listen(0, "0.0.0.0", listening.resolve);
  await listening.promise;
  return { server, port: (server.address() as AddressInfo).port };
}

const LONG = 80 * 1024 * 1024;

/** A pod starts on a volume whose long conversation the database holds only at its start. */
export async function longUnsaved(
  scenarios: Scenarios,
  unused: Host,
  bytesPerSecond?: number
): Promise<void> {
  const { relay } = scenarios;
  const advertised = process.env.HOST_RECORDS_ADVERTISE_HOST;
  assert(advertised, "The kept volume needs an address of this machine for its database route");
  const volume = new KeptVolume();
  const target = new URL(readFileSync(scenarios.rig.databaseFile, "utf8").trim());
  const route = bytesPerSecond === undefined ? undefined : await slowRoute(target, bytesPerSecond);
  const note = (result: Json): void => {
    record(join(unused.dir, "long-unsaved.jsonl"), result);
    console.log(`LIST long-unsaved ${JSON.stringify(result)}`);
  };
  const taken = async (host: Host, name: string): Promise<string> => {
    const said = tag(`long-${name}`);
    await relay.publish(host.id, said);
    const delivery = await relay.delivery(host.id, said);
    await relay.done(delivery);
    return said;
  };
  const start = async (host: Host): Promise<number> => {
    const from = Date.now();
    await host.start(true);
    return Date.now() - from;
  };
  const length = async (host: Host, path: string): Promise<number> => {
    const [row] = await host.sql(
      `select row_to_json(t) from (select byte_len from public.omp_session_files where path='${path}') t`
    );
    return Number(row?.byte_len ?? 0);
  };
  try {
    const first = scenarios.host(join(unused.dir, "first"));
    first.keptConfig = volume.path;
    await first.start(false);
    const a = await taken(first, "a");
    await scenarios.shown(first, a);
    await Bun.sleep(LATE_SAVE_MS);
    const path = await first.sqlTranscriptPath();
    await first.kill(true);

    const short = scenarios.host(join(unused.dir, "short"), false, first.id, first.run);
    short.generation = first.generation;
    short.keptConfig = volume.path;
    const shortMs = await start(short);
    await Bun.sleep(LATE_SAVE_MS);
    await short.kill(true);
    const { row, copies } = volume.grow(first.id, LONG);

    const long = scenarios.host(join(unused.dir, "long"), false, first.id, first.run);
    long.generation = short.generation;
    long.keptConfig = volume.path;
    if (route !== undefined) long.sessionDatabase = { host: advertised, port: route.port };
    const before = await length(long, path);
    const from = Date.now();
    let longMs: number;
    try {
      longMs = await start(long);
    } catch (error) {
      note({ bytesPerSecond, shortMs, failedAfterMs: Date.now() - from, before, after: await length(long, path) });
      throw error;
    }
    const atTheStart = await length(long, path);
    await until(
      "the long conversation to be saved",
      async () => ((await length(long, path)) >= LONG ? true : undefined),
      300_000
    );
    const savedMs = Date.now() - from;
    const d = await taken(long, "d");
    await Bun.sleep(LATE_SAVE_MS * (route === undefined ? 1 : 4));
    const count = (raw: string): number[] => [
      matching(raw, long.id, a).length,
      matching(raw, long.id, d).length,
      raw.split("\n").filter((line) => line === row).length,
    ];
    const held = { row: count(await long.stored("transcript")), file: count(await long.file("transcript")) };
    note({ bytesPerSecond, shortMs, longMs, savedMs, before, atTheStart, copies, ...held });
    assert.equal(held.row[2], held.file[2], "The saved conversation lacks rows of the long one");
    assert(held.row[2]! >= copies, "Rows of the long conversation are gone");
    assert.deepEqual([held.row.slice(0, 2), held.file.slice(0, 2)], [[1, 1], [1, 1]]);
  } finally {
    route?.server.close();
    volume.remove();
  }
}
