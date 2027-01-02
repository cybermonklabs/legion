import { type Test, test } from "bun:test";
import { createReader, type Params } from "./store";

const loopback = (host: string) =>
  host === "localhost" || host === "[::1]" || /^127(?:\.\d{1,3}){3}$/.test(host);

/**
 * The reader settings for the ClickHouse that the store-fixture cases send their SQL to, or
 * undefined when `ACTIVITY_TEST_STORE_URL` names none. The cases never read the deployment's
 * `TRANSCRIPT_STORE_URL` or `ACTIVITY_TRANSCRIPT_STORE_URL`, which name the production store, or
 * a token file. A store on another host also needs `ACTIVITY_TEST_STORE_ALLOW_REMOTE=1`.
 */
export function testStore(env: NodeJS.ProcessEnv): NodeJS.ProcessEnv | undefined {
  const setting = env.ACTIVITY_TEST_STORE_URL;
  if (!setting) return undefined;
  let url: URL;
  try {
    url = new URL(setting);
  } catch {
    throw new Error("ACTIVITY_TEST_STORE_URL is not a URL.");
  }
  if (!loopback(url.hostname) && env.ACTIVITY_TEST_STORE_ALLOW_REMOTE !== "1")
    throw new Error(
      `ACTIVITY_TEST_STORE_URL names ${url.hostname}, which is not a loopback host. Set ACTIVITY_TEST_STORE_ALLOW_REMOTE=1 to send the store-fixture cases to a test store on another host.`
    );
  return { ACTIVITY_TRANSCRIPT_STORE_URL: url.href };
}

const settings = testStore(process.env);
const skip = settings === undefined;

/**
 * A case that sends SQL to the test store; it skips when `ACTIVITY_TEST_STORE_URL` names none.
 * Each registration calls `test.skipIf(skip)` at once, so the repository's timeout scan can read
 * it, and a case has the target's own time limit.
 */
export function storeTest(title: string, fn: Parameters<typeof test>[1]) {
  test.skipIf(skip)(title, fn);
}

/** `test.each` for store cases: `storeTest.each(rows)(title, fn)`. */
storeTest.each =
  <T extends Readonly<[unknown, ...unknown[]]>>(table: readonly T[]) =>
  (title: string, fn: Parameters<Test<T>>[1]) => {
    test.skipIf(skip).each(table)(title, fn);
  };

// The reader names the `transcripts` database, which a new test server, such as the one that
// bun_test_clickhouse starts, does not have yet. The first stand-in run creates it, empty.
let transcripts: Promise<void> | undefined;
function transcriptsDatabase(url: string) {
  transcripts ??= fetch(url, {
    method: "POST",
    body: "CREATE DATABASE IF NOT EXISTS transcripts",
    signal: AbortSignal.timeout(25_000),
  }).then(async (reply) => {
    if (!reply.ok)
      throw new Error(
        `The test store did not create the transcripts database: ${await reply.text()}`
      );
  });
  return transcripts;
}

export const quote = (v: string) =>
  `'${v
    .replaceAll("\\", "\\\\")
    .replaceAll("'", "\\'")
    .replaceAll("\n", "\\n")
    .replaceAll("\r", "\\r")
    .replaceAll("\t", "\\t")}'`;

export const inline = (type: string, rows: readonly string[]) =>
  `values(${quote(type)}, ${rows.join(", ")})`;

type Relation = string | ((args: Readonly<Record<string, string>>) => string);

function namedArguments(text: string) {
  const args: Record<string, string> = {};
  let depth = 0;
  let start = 0;
  for (let i = 0; i <= text.length; i++) {
    const c = text.charAt(i);
    if (c === "(" || c === "[") depth++;
    if (c === ")" || c === "]") depth--;
    if ((c === "," && depth === 0) || i === text.length) {
      const [name = "", ...value] = text.slice(start, i).split("=");
      args[name.trim()] = value.join("=").trim();
      start = i + 1;
    }
  }
  return args;
}

export async function runOn(
  sql: string,
  relations: Readonly<Record<string, Relation>>,
  params: Params = {}
) {
  let local = sql;
  for (const [name, rows] of Object.entries(relations)) {
    const from = `FROM ${name}`;
    let start = local.indexOf(from);
    if (start < 0) throw new Error(`the statement reads no ${name}`);
    while (start >= 0) {
      let end = start + from.length;
      let args: Record<string, string> = {};
      if (local.startsWith(" FINAL", end)) end += " FINAL".length;
      else if (local[end] === "(") {
        const open = end;
        let depth = 0;
        do {
          if (local[end] === "(") depth++;
          if (local[end] === ")") depth--;
          end++;
        } while (depth > 0 && end < local.length);
        args = namedArguments(local.slice(open + 1, end - 1));
      }
      const literal = typeof rows === "string" ? rows : rows(args);
      if (!literal.startsWith("values(") && !/^\(SELECT\b[\s\S]*\bFROM values\(/.test(literal))
        throw new Error(`use literal values for ${name}`);
      const stand = `FROM ${literal}`;
      local = `${local.slice(0, start)}${stand}${local.slice(end)}`;
      start = local.indexOf(from, start + stand.length);
    }
  }
  local = local
    .replace(/(\s)PREWHERE (.*(?:\n\s*AND .*)*)\n(\s*)WHERE /g, "$1WHERE ($2)\n$3AND ")
    .replace(/(\s)PREWHERE /g, "$1WHERE ");
  const names = local.replace(/["`]/g, "");
  const withoutComments = names.replace(/\/\*[\s\S]*?\*\/|--[^\n]*/g, " ");
  const production = /\b(?:events|transcripts|system)\s*\./i;
  if (production.test(names) || production.test(withoutComments))
    throw new Error("literal SQL fixture still names a production relation");
  if (!settings?.ACTIVITY_TRANSCRIPT_STORE_URL)
    throw new Error("the stand-in runs need ACTIVITY_TEST_STORE_URL");
  await transcriptsDatabase(settings.ACTIVITY_TRANSCRIPT_STORE_URL);
  const store = createReader(settings);
  const decode = (raw: unknown) => raw as Record<string, unknown>;
  return Array.fromAsync(store(local, params, decode, AbortSignal.timeout(25_000)));
}
