/**
 * The check that no production body or credential is kept in a run's records: every member of a
 * Job's `artifacts.tar.gz` (a gzip tar archive), and plain files such as a `parity.json` or the
 * body of a pull request. An input that is a gzip stream is read as such an archive. A member that
 * is a gzip stream (a `.gz` attachment) or a zip archive (a Playwright `trace.zip`), and a plain
 * file that is a zip archive, are read inflated, each zip entry with its name, and so is an archive
 * or a stream they hold.
 *
 *   bun e2e/acceptance/artifact-leak-check.ts --forbidden <file outside the repository> \
 *     [--rule strict|loopback-exempt] <artifacts.tar.gz | file>...
 *
 * The forbidden file names, one per line, what only production holds: the deployment's origin, the
 * configured login, the Cloud Logging project, location, bucket, view and namespace, and the
 * production object ids a sizing read. This repository is public, so that file is kept outside it,
 * and one inside it is refused. Each rule counts its matches in every member's bytes, inflated
 * where they are compressed, and in the names of an archive's members and a zip's entries:
 *
 * - `forbidden`: a line of the forbidden file, in any case, standing whole: no letter, digit or
 *   `_` beside an end of it that is one.
 * - `authorization`: an Authorization header with a scheme and a value, or a Bearer credential.
 * - `session-cookie`: Dispatch's session or principal cookie, or Identity-Aware Proxy's cookie,
 *   holding a value, as a `name=value` pair or a cookie object, or a session cookie's signed value
 *   alone. The process-pin cookies of the two-process harness (`e2e/harness-processes.ts`) are
 *   none of these. Under `--rule loopback-exempt` (`strict`, the default, counts every one), a
 *   session cookie in a Playwright trace's record of the Job's own server's traffic counts only
 *   where its signed value names a login of the forbidden file: a network entry whose request's
 *   host is exactly 127.0.0.1, ::1 or localhost, and every record of a call that names at least
 *   one host, each such a host: its absolute URL, each URL its log says it requested (every hop of
 *   a redirect), its result's URL and its added cookies' domains. That cookie is the session of
 *   the server the Job started, no production credential; any other record, a console message
 *   included, counts.
 * - `token`: a token in its issuer's form: a Google access or refresh token, a GitHub token, a JWT
 *   (an OIDC ID token or an IAP assertion), a Dispatch personal token, or an OAuth
 *   `access_token`, `refresh_token` or `id_token` field holding a value.
 * - `production-record`: a member named `production.md` or `production.err`, which
 *   `inbox-open-press.sh` writes in its production mode.
 *
 * It prints one line for each input, `<input>: <n> files under the <cookie rule> rule, <rule>
 * <count>, ...` or `<input>: <n> files under the <cookie rule> rule, no finding`, and never a
 * matched text or a member's name. It exits 0 when no rule counted anything, 1 when one did, and
 * 2 when its command line, the forbidden file or an input cannot be read, a compressed member that
 * cannot be inflated included; each input it cannot read is named on stderr, and the inputs it
 * read still print their counts.
 */

import { readFileSync, realpathSync } from "node:fs";
import { basename, sep } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";
import { gunzipSync, inflateRawSync } from "node:zlib";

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

/** A session cookie's signed value, the login it names base64url-encoded in its second part. */
const SIGNED_SESSION = String.raw`\b2\.([\w-]{2,})\.\d+\.\d{13}\.[0-9a-f]{64}\b`;

const SESSION_COOKIE = new RegExp(
  [
    String.raw`(?<![\w-])(?:${SESSION_COOKIES})=[^\s;,"'&\\]+`,
    namedValue(SESSION_COOKIES),
    SIGNED_SESSION,
  ].join("|"),
  "g"
);

/** How a session cookie counts: under `strict`, wherever it stands; under `loopback-exempt`, not
 *  in a trace record of the Job's own server's traffic (`serverTraffic`) unless it names a login of
 *  the forbidden file. */
const COOKIE_RULES = ["strict", "loopback-exempt"] as const;
type CookieRule = (typeof COOKIE_RULES)[number];

/** The hosts the Job's own server answers on, as a URL's `hostname` or a cookie's `domain` spells
 *  them; a lookalike such as `127.0.0.1.example` or `localhost.example` is none of them. */
const LOOPBACK_HOSTS: ReadonlySet<string> = new Set(["127.0.0.1", "localhost", "[::1]", "::1"]);

const loopbackUrl = (url: unknown) =>
  typeof url === "string" && LOOPBACK_HOSTS.has(URL.parse(url)?.hostname ?? "");

const field = (value: unknown, key: string): unknown =>
  value !== null && typeof value === "object" ? (value as Record<string, unknown>)[key] : undefined;

/** A call's log line of a request it sent, one for each hop of a redirect: `→ GET <url>`. */
const REQUEST_LOG = /^\u2192 [A-Z]+ (\S+)$/u;

/** The hosts one trace record names for its call: a `before`'s `params.url` where it is absolute (a
 *  relative one names no host until the call resolves it), each URL its log says it requested, its
 *  `after`'s `result.response.url`, and the domain of each cookie it adds (or its `url`'s host, or
 *  none). */
function callHosts(record: unknown): string[] {
  const hostOf = (url: unknown) => (typeof url === "string" ? URL.parse(url)?.hostname : undefined);
  const params = field(record, "params");
  const cookies = field(params, "cookies");
  const message = field(record, "message");
  const named = [
    hostOf(field(params, "url")),
    hostOf(typeof message === "string" ? REQUEST_LOG.exec(message)?.[1] : undefined),
    hostOf(field(field(field(record, "result"), "response"), "url")),
  ].filter((host) => host !== undefined);
  if (Array.isArray(cookies))
    for (const cookie of cookies) {
      const domain = field(cookie, "domain");
      named.push(typeof domain === "string" ? domain : (hostOf(field(cookie, "url")) ?? ""));
    }
  return named;
}

/** The calls of a trace entry that are the Job's own server's traffic: those whose records name at
 *  least one host (`callHosts`), each a loopback host. */
function ownCalls(records: readonly unknown[]): ReadonlySet<string> {
  const hosts = new Map<string, string[]>();
  for (const record of records) {
    const callId = field(record, "callId");
    if (typeof callId === "string")
      hosts.set(callId, [...(hosts.get(callId) ?? []), ...callHosts(record)]);
  }
  return new Set(
    [...hosts]
      .filter(([, named]) => named.length > 0 && named.every((host) => LOOPBACK_HOSTS.has(host)))
      .map(([callId]) => callId)
  );
}

/** Whether a trace record is the Job's own server's traffic: a network entry whose request's host
 *  is a loopback host, or any record (its call, its log, its result) of one of `own` calls. Every
 *  other record, a console message among them, is not, whatever it holds. */
function serverTraffic(record: unknown, own: ReadonlySet<string>): boolean {
  if (field(record, "type") === "resource-snapshot")
    return loopbackUrl(field(field(field(record, "snapshot"), "request"), "url"));
  const callId = field(record, "callId");
  return typeof callId === "string" && own.has(callId);
}

/** Whether a session cookie's matched text holds a signed value naming one of `logins`. */
function namesLogin(cookie: string, logins: ReadonlySet<string>): boolean {
  for (const [, login] of cookie.matchAll(new RegExp(SIGNED_SESSION, "g")))
    if (
      logins.has(
        Buffer.from(login ?? "", "base64url")
          .toString("utf8")
          .toLowerCase()
      )
    )
      return true;
  return false;
}

/** Counts the rules in a trace entry (one JSON record a line) under `loopback-exempt`: in the Job's
 *  own server's traffic a session cookie counts only where it names a login of the forbidden file,
 *  and every other rule counts as anywhere. A line that is no JSON counts whole. */
function countTraceRecords(
  found: Map<Rule, number>,
  scanners: readonly Scanner[],
  text: string,
  logins: ReadonlySet<string>
): void {
  const lines = text.split("\n").filter((line) => line.trim() !== "");
  const records = lines.map((line) => {
    try {
      // The counts read each line's bytes as Latin-1; its record is read as the UTF-8 it is.
      return {
        line,
        record: JSON.parse(Buffer.from(line, "latin1").toString("utf8")) as unknown,
        parsed: true,
      };
    } catch {
      return { line, record: undefined, parsed: false };
    }
  });
  // A call names the URLs it resolved only in its later records, after the request that set or
  // sent a cookie, so every record is read before any is judged.
  const own = ownCalls(records.map(({ record }) => record));
  for (const { line, record, parsed } of records) {
    if (!parsed || !serverTraffic(record, own)) {
      countMatches(found, scanners, line);
      continue;
    }
    countMatches(
      found,
      scanners.filter(({ rule }) => rule !== "session-cookie"),
      line
    );
    const named = (line.match(SESSION_COOKIE) ?? []).filter((cookie) => namesLogin(cookie, logins));
    if (named.length > 0)
      found.set("session-cookie", (found.get("session-cookie") ?? 0) + named.length);
  }
}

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

const gzipped = (bytes: Buffer) => bytes[0] === 0x1f && bytes[1] === 0x8b;
const zipped = (bytes: Buffer) =>
  bytes.length >= 4 &&
  (bytes.readUInt32LE(0) === 0x04034b50 || bytes.readUInt32LE(0) === 0x06054b50);

/** The entries of a zip archive, by its central directory, each stored or deflated, inflated. An
 *  archive this cannot read whole (zip64, encrypted, another compression) is refused, never
 *  skipped. */
function* zipEntries(zip: Buffer): Generator<{ name: string; content: Buffer }> {
  let end = -1;
  for (let at = zip.length - 22; at >= Math.max(0, zip.length - 22 - 0xffff); at -= 1)
    if (zip.readUInt32LE(at) === 0x06054b50) {
      end = at;
      break;
    }
  if (end === -1) throw new Error("the zip archive has no end of its central directory");
  const count = zip.readUInt16LE(end + 10);
  let at = zip.readUInt32LE(end + 16);
  if (count === 0xffff || at === 0xffffffff) throw new Error("the zip archive is a zip64 archive");
  for (let index = 0; index < count; index += 1) {
    if (at + 46 > zip.length || zip.readUInt32LE(at) !== 0x02014b50)
      throw new Error(`the zip directory entry at byte ${at} is malformed`);
    const flags = zip.readUInt16LE(at + 8);
    const method = zip.readUInt16LE(at + 10);
    const size = zip.readUInt32LE(at + 20);
    const nameLength = zip.readUInt16LE(at + 28);
    const local = zip.readUInt32LE(at + 42);
    const name = zip.toString("utf8", at + 46, at + 46 + nameLength);
    at += 46 + nameLength + zip.readUInt16LE(at + 30) + zip.readUInt16LE(at + 32);
    if (flags & 1) throw new Error(`the zip entry at byte ${local} is encrypted`);
    if (size === 0xffffffff || local === 0xffffffff)
      throw new Error("the zip archive is a zip64 archive");
    if (local + 30 > zip.length || zip.readUInt32LE(local) !== 0x04034b50)
      throw new Error(`the zip entry at byte ${local} is malformed`);
    const start = local + 30 + zip.readUInt16LE(local + 26) + zip.readUInt16LE(local + 28);
    if (start + size > zip.length)
      throw new Error(`the zip entry at byte ${local} runs past the end of the archive`);
    const data = zip.subarray(start, start + size);
    if (method === 0) yield { name, content: data };
    else if (method === 8) yield { name, content: inflateRawSync(data) };
    else throw new Error(`the zip entry at byte ${local} is compressed by method ${method}`);
  }
}

function countMatches(found: Map<Rule, number>, scanners: readonly Scanner[], text: string): void {
  for (const { rule, pattern } of scanners) {
    const count = text.match(pattern)?.length ?? 0;
    if (count > 0) found.set(rule, (found.get(rule) ?? 0) + count);
  }
}

/** The session-cookie rule a run judges by, and the forbidden file's lines in lower case, the
 *  logins a session cookie may name. */
interface Judging {
  readonly rule: CookieRule;
  readonly logins: ReadonlySet<string>;
}

/** A zip entry of a Playwright trace's records (`<n>-trace.trace`, `test.trace`,
 *  `trace.network`). */
const traceRecords = (name: string) => /\.(?:trace|network)$/.test(name);

/** Counts the rules in `content`, inflated where it is a gzip stream or a zip archive, and in the
 *  name of each zip entry; under `loopback-exempt`, a trace's records by `countTraceRecords`. */
function countContent(
  found: Map<Rule, number>,
  scanners: readonly Scanner[],
  content: Buffer,
  judging: Judging
): void {
  if (gzipped(content)) countContent(found, scanners, gunzipSync(content), judging);
  else if (zipped(content))
    for (const entry of zipEntries(content)) {
      countMatches(found, scanners, entry.name);
      if (
        judging.rule === "loopback-exempt" &&
        traceRecords(entry.name) &&
        !gzipped(entry.content) &&
        !zipped(entry.content)
      )
        countTraceRecords(found, scanners, entry.content.toString("latin1"), judging.logins);
      else countContent(found, scanners, entry.content, judging);
    }
  else countMatches(found, scanners, content.toString("latin1"));
}

/** What one input holds: its files, and the count of each rule that found anything. */
interface Scan {
  readonly files: number;
  readonly found: Map<Rule, number>;
}

function scanInput(path: string, scanners: readonly Scanner[], judging: Judging): Scan {
  const bytes = readFileSync(path);
  const archived = path.endsWith(".tar.gz") || path.endsWith(".tgz") || gzipped(bytes);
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
    countContent(found, scanners, member.content, judging);
  }
  return { files, found };
}

const USAGE =
  "usage: bun e2e/acceptance/artifact-leak-check.ts --forbidden <file outside the repository> [--rule strict|loopback-exempt] <artifacts.tar.gz | file>...";

function commandLine(args: string[]): { forbidden: string; rule: CookieRule; inputs: string[] } {
  let parsed: { values: { forbidden?: string; rule?: string }; positionals: string[] };
  try {
    parsed = parseArgs({
      args,
      allowPositionals: true,
      options: { forbidden: { type: "string" }, rule: { type: "string", default: "strict" } },
    });
  } catch {
    throw new Error(USAGE);
  }
  const { forbidden, rule } = parsed.values;
  if (forbidden === undefined || parsed.positionals.length === 0) throw new Error(USAGE);
  const named = COOKIE_RULES.find((each) => each === rule);
  if (named === undefined) throw new Error(USAGE);
  return { forbidden, rule: named, inputs: parsed.positionals };
}

if (import.meta.main) {
  let scanners: Scanner[];
  let inputs: string[];
  let judging: Judging;
  try {
    const parsed = commandLine(process.argv.slice(2));
    inputs = parsed.inputs;
    const strings = forbiddenStrings(parsed.forbidden);
    judging = { rule: parsed.rule, logins: new Set(strings.map((line) => line.toLowerCase())) };
    scanners = [
      { rule: "forbidden", pattern: forbiddenPattern(strings) },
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
      scan = scanInput(input, scanners, judging);
    } catch (error) {
      console.error(`${input}: cannot be read: ${messageOf(error)}`);
      unread = true;
      continue;
    }
    const counts = RULES.filter((rule) => scan.found.has(rule)).map(
      (rule) => `${rule} ${scan.found.get(rule)}`
    );
    console.log(
      `${input}: ${scan.files} ${scan.files === 1 ? "file" : "files"} under the ${judging.rule} rule, ${counts.length === 0 ? "no finding" : counts.join(", ")}`
    );
    found ||= counts.length > 0;
  }
  process.exitCode = unread ? 2 : found ? 1 : 0;
}
