/**
 * The check that no production body or credential is kept in a run's records: every member of a
 * Job's `artifacts.tar.gz` (a gzip tar archive), and plain files such as a `parity.json` or the
 * body of a pull request.
 *
 *   bun e2e/acceptance/artifact-leak-check.ts --forbidden <file outside the repository> \
 *     <artifacts.tar.gz | file>...
 *
 * The forbidden file names, one per line, what only production holds: the deployment's origin, the
 * configured login, the Cloud Logging project, location, bucket, view and namespace, and the
 * production object ids a sizing read. This repository is public, so that file is kept outside it,
 * and one inside it is refused. Each rule counts its matches in every member's bytes, and in the
 * names of an archive's members:
 *
 * - `forbidden`: a line of the forbidden file, in any case, standing whole: no letter, digit or
 *   `_` beside an end of it that is one.
 * - `authorization`: an Authorization header with a scheme and a value, or a Bearer credential.
 * - `session-cookie`: Dispatch's session or principal cookie, or Identity-Aware Proxy's cookie,
 *   holding a value, as a `name=value` pair or a cookie object, or a session cookie's signed value
 *   alone. The process-pin cookies of the two-process harness (`e2e/harness-processes.ts`) are
 *   none of these.
 * - `token`: a token in its issuer's form: a Google access or refresh token, a GitHub token, a JWT
 *   (an OIDC ID token or an IAP assertion), a Dispatch personal token, or an OAuth
 *   `access_token`, `refresh_token` or `id_token` field holding a value.
 * - `production-record`: a member named `production.md` or `production.err`, which
 *   `inbox-open-press.sh` writes in its production mode.
 *
 * It prints one line for each input, `<input>: <n> files, <rule> <count>, ...` or
 * `<input>: <n> files, no finding`, and never a matched text or a member's name. It exits 0 when no
 * rule counted anything, 1 when one did, and 2 when its command line, the forbidden file or an
 * input cannot be read; each input it cannot read is named on stderr, and the inputs it read still
 * print their counts.
 */

import { readFileSync, realpathSync } from "node:fs";
import { basename, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { gunzipSync } from "node:zlib";

const RULES = [
  "forbidden",
  "authorization",
  "session-cookie",
  "token",
  "production-record",
] as const;
type Rule = (typeof RULES)[number];

interface Scanner {
  readonly rule: Rule;
  readonly pattern: RegExp;
}

const REPOSITORY = fileURLToPath(new URL("../../../..", import.meta.url));

const PRODUCTION_RECORDS: Record<string, true> = { "production.md": true, "production.err": true };

/** A quote around a key or a value, bare, or escaped as it is in JSON held inside a string. */
const QUOTE = String.raw`(?:\\?["'])?`;

/** A JSON object's `"name"` and `"value"` members, in either order, the name one of `names` and
 *  the value not empty: the shape of a HAR header and of a Playwright or HAR cookie. */
function namedValue(names: string): string {
  const name = String.raw`"name"\s*:\s*"(?:${names})"`;
  const value = String.raw`"value"\s*:\s*"[^"]+"`;
  return `${name}[^{}]*?${value}|${value}[^{}]*?${name}`;
}

const AUTHORIZATION = new RegExp(
  [
    String.raw`\bauthorization${QUOTE}[ \t]*[:=][ \t]*${QUOTE}[a-z][a-z0-9-]*[ \t]+[\w.~+/=-]+`,
    namedValue("(?:proxy-)?authorization"),
    // A digit or a symbol in the credential keeps prose ("an agent bearer token") out.
    String.raw`\bbearer[ \t]+(?=[\w.~+/-]*[\d_.~+/-])[\w.~+/-]{8,}=*`,
  ].join("|"),
  "gi"
);

const SESSION_COOKIES = String.raw`dsession|dprincipal|(?:__Host-)?GCP_IAA?P_AUTH_TOKEN\w*`;

const SESSION_COOKIE = new RegExp(
  [
    String.raw`(?<![\w-])(?:${SESSION_COOKIES})=[^\s;,"'&\\]+`,
    namedValue(SESSION_COOKIES),
    String.raw`\b2\.[\w-]{2,}\.\d+\.\d{13}\.[0-9a-f]{64}\b`,
  ].join("|"),
  "g"
);

const TOKEN = new RegExp(
  [
    String.raw`\bya29\.[\w-]{20,}`,
    String.raw`\b1//0[\w-]{20,}`,
    String.raw`\bgh[opsur]_[A-Za-z0-9]{36,}`,
    String.raw`\bgithub_pat_\w{22,}`,
    String.raw`\bdsp_[\w-]{43}`,
    String.raw`\beyJ[\w-]{8,}\.eyJ[\w-]{8,}\.[\w-]{8,}`,
    String.raw`\b(?:access|refresh|id)_token${QUOTE}[ \t]*[:=][ \t]*${QUOTE}[\w.~+/-]{8,}`,
  ].join("|"),
  "g"
);

/** The forbidden strings as one pattern over a member's bytes read as Latin-1, so each string is
 *  matched by its UTF-8 bytes; the longest first, so a string that holds another counts once. */
function forbiddenPattern(strings: readonly string[]): RegExp {
  const alternatives = [...strings]
    .sort((a, b) => b.length - a.length)
    .map((text) => {
      const bytes = Buffer.from(text, "utf8").toString("latin1");
      const escaped = bytes.replace(/[.*+?^${}()|[\]\\/]/g, "\\$&");
      return `${/^\w/.test(bytes) ? String.raw`(?<!\w)` : ""}${escaped}${/\w$/.test(bytes) ? String.raw`(?!\w)` : ""}`;
    });
  return new RegExp(alternatives.join("|"), "gi");
}

function forbiddenStrings(path: string): string[] {
  let real: string;
  let text: string;
  try {
    real = realpathSync(path);
    text = readFileSync(real, "utf8");
  } catch (error) {
    throw new Error(`the forbidden file ${path} cannot be read: ${messageOf(error)}`);
  }
  const repository = realpathSync(REPOSITORY);
  if (real.startsWith(`${repository}${sep}`))
    throw new Error(
      `the forbidden file ${path} is inside the repository ${repository}; it names production, so keep it outside, where it cannot be committed`
    );
  const strings = text
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line !== "");
  if (strings.length === 0)
    throw new Error(`the forbidden file ${path} names no string: write one on each line`);
  return strings;
}

function messageOf(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

interface Member {
  readonly name: string;
  readonly file: boolean;
  readonly content: Buffer;
}

const BLOCK = 512;

/** `bytes` up to their first NUL, read as UTF-8, as a tar header holds a name. */
function cString(bytes: Buffer): string {
  const end = bytes.indexOf(0);
  return bytes.subarray(0, end === -1 ? bytes.length : end).toString("utf8");
}

function octal(header: Buffer, start: number, end: number, offset: number): number {
  const text = cString(header.subarray(start, end)).trim();
  if (!/^[0-7]*$/.test(text))
    throw new Error(`the tar header at byte ${offset} holds a number that is not octal`);
  return text === "" ? 0 : Number.parseInt(text, 8);
}

function checksumHolds(header: Buffer, offset: number): boolean {
  let sum = 0;
  for (let at = 0; at < BLOCK; at += 1) sum += at >= 148 && at < 156 ? 0x20 : (header[at] ?? 0);
  return sum === octal(header, 148, 156, offset);
}

/** The `path` record of a pax extended header's records (`<length> <key>=<value>\n` each). */
function paxPath(records: Buffer, offset: number): string | undefined {
  let path: string | undefined;
  for (let at = 0; at < records.length; ) {
    const space = records.indexOf(0x20, at);
    const length = Number.parseInt(records.toString("latin1", at, space), 10);
    if (space === -1 || !(length > space - at + 1) || at + length > records.length)
      throw new Error(`the pax header at byte ${offset} is malformed`);
    const record = records.toString("utf8", space + 1, at + length - 1);
    const equals = record.indexOf("=");
    if (record.slice(0, equals) === "path") path = record.slice(equals + 1);
    at += length;
  }
  return path;
}

/** The members of a tar archive, each named by its GNU long-name or pax header where it has one.
 *  An archive that ends before its end-of-archive block, or a header whose checksum fails, is no
 *  tar archive this reads. */
function* tarMembers(tar: Buffer): Generator<Member> {
  let longName: string | undefined;
  for (let at = 0; ; ) {
    if (at + BLOCK > tar.length)
      throw new Error(`the archive ends inside a tar header at byte ${at}`);
    const header = tar.subarray(at, at + BLOCK);
    if (header.every((byte) => byte === 0)) return;
    if (!checksumHolds(header, at))
      throw new Error(`the tar header at byte ${at} fails its checksum`);
    const size = octal(header, 124, 136, at);
    const start = at + BLOCK;
    if (start + size > tar.length)
      throw new Error(`the member at byte ${at} runs past the end of the archive`);
    const content = tar.subarray(start, start + size);
    const offset = at;
    at = start + Math.ceil(size / BLOCK) * BLOCK;
    const type = String.fromCharCode(header[156] ?? 0);
    if (type === "L") longName = cString(content);
    else if (type === "x") longName = paxPath(content, offset) ?? longName;
    if (type === "L" || type === "x" || type === "K" || type === "g") continue;
    const prefix =
      header.toString("latin1", 257, 263) === "ustar\0" ? cString(header.subarray(345, 500)) : "";
    const stored = cString(header.subarray(0, 100));
    yield {
      name: longName ?? (prefix === "" ? stored : `${prefix}/${stored}`),
      file: type === "0" || type === "\0" || type === "7",
      content,
    };
    longName = undefined;
  }
}

function countMatches(found: Map<Rule, number>, scanners: readonly Scanner[], text: string): void {
  for (const { rule, pattern } of scanners) {
    const count = text.match(pattern)?.length ?? 0;
    if (count > 0) found.set(rule, (found.get(rule) ?? 0) + count);
  }
}

/** What one input holds: its files, and the count of each rule that found anything. */
interface Scan {
  readonly files: number;
  readonly found: Map<Rule, number>;
}

function scanInput(path: string, scanners: readonly Scanner[]): Scan {
  const bytes = readFileSync(path);
  const archived =
    path.endsWith(".tar.gz") || path.endsWith(".tgz") || (bytes[0] === 0x1f && bytes[1] === 0x8b);
  const members = archived
    ? tarMembers(gunzipSync(bytes))
    : [{ name: basename(path), file: true, content: bytes }];
  const found = new Map<Rule, number>();
  let files = 0;
  for (const member of members) {
    // A plain file's name is the one its caller gave it, not the run's.
    if (archived) countMatches(found, scanners, member.name);
    if (PRODUCTION_RECORDS[basename(member.name)] === true)
      found.set("production-record", (found.get("production-record") ?? 0) + 1);
    if (!member.file) continue;
    files += 1;
    countMatches(found, scanners, member.content.toString("latin1"));
  }
  return { files, found };
}

const USAGE =
  "usage: bun e2e/acceptance/artifact-leak-check.ts --forbidden <file outside the repository> <artifacts.tar.gz | file>...";

function commandLine(args: string[]): { forbidden: string; inputs: string[] } {
  let parsed: { values: { forbidden?: string }; positionals: string[] };
  try {
    parsed = parseArgs({
      args,
      allowPositionals: true,
      options: { forbidden: { type: "string" } },
    });
  } catch {
    throw new Error(USAGE);
  }
  const forbidden = parsed.values.forbidden;
  if (forbidden === undefined || parsed.positionals.length === 0) throw new Error(USAGE);
  return { forbidden, inputs: parsed.positionals };
}

if (import.meta.main) {
  let scanners: Scanner[];
  let inputs: string[];
  try {
    const parsed = commandLine(process.argv.slice(2));
    inputs = parsed.inputs;
    scanners = [
      { rule: "forbidden", pattern: forbiddenPattern(forbiddenStrings(parsed.forbidden)) },
      { rule: "authorization", pattern: AUTHORIZATION },
      { rule: "session-cookie", pattern: SESSION_COOKIE },
      { rule: "token", pattern: TOKEN },
    ];
  } catch (error) {
    console.error(messageOf(error));
    process.exit(2);
  }
  let unread = false;
  let found = false;
  for (const input of inputs) {
    let scan: Scan;
    try {
      scan = scanInput(input, scanners);
    } catch (error) {
      console.error(`${input}: cannot be read: ${messageOf(error)}`);
      unread = true;
      continue;
    }
    const counts = RULES.filter((rule) => scan.found.has(rule)).map(
      (rule) => `${rule} ${scan.found.get(rule)}`
    );
    console.log(
      `${input}: ${scan.files} ${scan.files === 1 ? "file" : "files"}, ${counts.length === 0 ? "no finding" : counts.join(", ")}`
    );
    found ||= counts.length > 0;
  }
  process.exitCode = unread ? 2 : found ? 1 : 0;
}
