/** What `e2e/acceptance/artifact-leak-check.ts`, the scan of a run of record's artifacts for a
 *  production body or credential, finds. Each row packs small records as the remote runner packs
 *  a Job's artifacts (`tar -czf <archive> -C <parent> <name>`): an untouched c-open record, whose
 *  report and server log name only the lab's loopback origin and quote the server's refusal of a
 *  bearer in words; an untouched c-thread old-client record, whose attachment keeps the
 *  process-pin cookies `e2e/inbox-thread-old-client.multiprocess.e2e.ts` reads back (values `a`
 *  and `b`) at a path longer than a tar header's name field, and whose log carries the pin cookies
 *  as a Cookie header; an untouched `parity.json`; and a pull request body. Every other row plants
 *  one leak in a copy and reads which rule counts it. Each planted credential is made at run time
 *  from random bytes, so no token-shaped literal is committed, and the forbidden strings are
 *  made-up `.example` names. */

import { beforeAll, expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { deflateRawSync, gzipSync } from "node:zlib";

import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { type Printed, printed, said } from "./production-look-fixture";

const cli = join(import.meta.dir, "../acceptance/artifact-leak-check.ts");
const work = temporaryDirectory("artifact-leak-check");

const origin = "https://dispatch.leak-check.example";
const login = "leak-check-login";
const objectId = "6f9b3b1e-0d43-4a59-9d55-2f1d0f6a7c21";
const forbiddenLines = [
  origin,
  login,
  "leak-check-logging-project",
  "leak-check-location",
  "leak-check-bucket",
  "leak-check-view",
  "leak-check-namespace",
  objectId,
];

type Tree = Readonly<Record<string, string | Uint8Array>>;

const copen: Tree = {
  "out/placement.json": '{"placement":{"node":"node-a","cpuRequestMillis":6000,"timed":true}}\n',
  "out/press/head.json":
    '{"commit":"0123456789abcdef0123456789abcdef01234567","gvisor":false,"cpus":6}\n',
  "out/press/run.json": '{"mode":"gate","seed":"production","samples":20}\n',
  "out/press/report.md":
    "# c-open gate\n\nServed at http://127.0.0.1:41234 by two processes.\n\n| cell | p90 |\n| --- | --- |\n| thread desktop | 182 ms |\n",
  "out/press/server.log": [
    'time=2026-12-17T10:00:00Z level=INFO msg="dispatch: access" method=GET path=/api/v1/inbox status=200 elapsed_ms=12 caller_kind=person host=127.0.0.1:41234',
    'time=2026-12-17T10:00:01Z level=INFO msg="dispatch: access" method=GET path=/api/v1/issues status=401 elapsed_ms=1 caller_kind=anonymous error="invalid bearer token"',
    'time=2026-12-17T10:00:02Z level=WARN msg="dispatch: refused" error="reply requires an agent bearer token"',
    "",
  ].join("\n"),
  "out/press/shots/thread-desktop.png": Uint8Array.from({ length: 256 }, (_, at) => at),
};

const attachmentDirectory =
  "out/old-client/test-results/inbox-thread-old-client-mu-4f2a1-registry-rename-keeps-the-old-window-chromium";

const pinCookies = [
  { name: "dispatch-e2e-page", value: "b", domain: "127.0.0.1", path: "/" },
  { name: "dispatch-e2e-api", value: "a", domain: "127.0.0.1", path: "/" },
];

function registryRouting(cookies: readonly object[], extra: object = {}): string {
  return `${JSON.stringify(
    {
      held: { status: 200, attribution: "b", pinHeader: "b" },
      pinCookies: cookies,
      proxied: [
        { id: "7", path: "/api/v1/agents/states?session=s-1", method: "GET", upstream: "b" },
      ],
      reads: [],
      ...extra,
    },
    null,
    2
  )}\n`;
}

const playwrightLog = [
  "[chromium] old client registry rename",
  "  cookie: dispatch-e2e-process=a; dispatch-e2e-page=b; dispatch-e2e-api=a",
  "  X-Dispatch-E2E-Process: b",
  "",
].join("\n");

const oldClient: Tree = {
  [`${attachmentDirectory}/registry-routing.json`]: registryRouting(pinCookies),
  "out/old-client/playwright.log": playwrightLog,
};

const parity = `${JSON.stringify(
  {
    build: "candidate",
    records: [
      {
        key: "thread/own-send",
        evidence: {
          responses: [{ status: 200, headers: { "content-type": "application/json" } }],
        },
      },
    ],
  },
  null,
  2
)}\n`;

const pullRequestBody =
  "Opening an Inbox thread reaches its native paint within 200 ms.\n\nThe gates ran against http://127.0.0.1:41234.\n";

/** A directory below `out/press` whose path alone is longer than `length` characters. */
function deepDirectory(length: number): string {
  const parts: string[] = [];
  while (parts.join("/").length <= length) parts.push(`level-${parts.length}-${"d".repeat(90)}`);
  return `out/press/${parts.join("/")}`;
}

let made = 0;

/** `tree` written under a directory of its own and packed by `tar <flags> <archive> -C <dir> out`,
 *  as the runner packs a Job's artifacts; answers the archive's path. */
function pack(
  name: string,
  tree: Tree,
  flags: readonly string[] = ["-czf"],
  extension = "tar.gz"
): string {
  made += 1;
  const root = join(work, `${name}-${made}`);
  for (const [path, content] of Object.entries(tree)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), content);
  }
  const archive = join(work, `${name}-${made}.${extension}`);
  const packed = Bun.spawnSync(["tar", ...flags, archive, "-C", root, "out"]);
  if (!packed.success) throw new Error(`tar: ${packed.stderr.toString()}`);
  return archive;
}

function file(name: string, content: string | Uint8Array): string {
  made += 1;
  const path = join(work, `${made}-${name}`);
  writeFileSync(path, content);
  return path;
}

/** `entries` as a zip archive whose entries are each deflated, as Playwright writes a trace, or
 *  compressed by `method` (0 stores them), with general-purpose `flags`, or with the zip64 marker
 *  in place of each entry's size. */
function zipOf(
  entries: Readonly<Record<string, string | Uint8Array>>,
  {
    method = 8,
    flags = 0,
    zip64 = false,
  }: { method?: number; flags?: number; zip64?: boolean } = {}
): Buffer {
  const parts: Buffer[] = [];
  const directory: Buffer[] = [];
  let offset = 0;
  for (const [name, text] of Object.entries(entries)) {
    const data = Buffer.from(text);
    const deflated = method === 8 ? deflateRawSync(data) : data;
    const path = Buffer.from(name);
    const crc = Bun.hash.crc32(data);
    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0);
    local.writeUInt16LE(20, 4);
    local.writeUInt16LE(flags, 6);
    local.writeUInt16LE(method, 8);
    local.writeUInt32LE(crc, 14);
    local.writeUInt32LE(deflated.length, 18);
    local.writeUInt32LE(data.length, 22);
    local.writeUInt16LE(path.length, 26);
    const central = Buffer.alloc(46);
    central.writeUInt32LE(0x02014b50, 0);
    central.writeUInt16LE(20, 4);
    central.writeUInt16LE(20, 6);
    central.writeUInt16LE(flags, 8);
    central.writeUInt16LE(method, 10);
    central.writeUInt32LE(crc, 16);
    central.writeUInt32LE(zip64 ? 0xffffffff : deflated.length, 20);
    central.writeUInt32LE(data.length, 24);
    central.writeUInt16LE(path.length, 28);
    central.writeUInt32LE(offset, 42);
    parts.push(local, path, deflated);
    directory.push(central, path);
    offset += local.length + path.length + deflated.length;
  }
  const listed = Buffer.concat(directory);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0);
  end.writeUInt16LE(directory.length / 2, 8);
  end.writeUInt16LE(directory.length / 2, 10);
  end.writeUInt32LE(listed.length, 12);
  end.writeUInt32LE(offset, 16);
  return Buffer.concat([...parts, listed, end]);
}

/** A Playwright trace whose network log holds the read of `url`. */
const trace = (url: string) =>
  zipOf({
    "trace.network": `${JSON.stringify({ type: "resource-snapshot", snapshot: { request: { url } } })}\n`,
    "trace.trace": `${JSON.stringify({ type: "context-options", title: "registry rename" })}\n`,
  });

let forbidden = "";

beforeAll(() => {
  forbidden = file("forbidden.txt", `${forbiddenLines.join("\n")}\n`);
});

const check = (...args: readonly string[]) =>
  runBounded({
    argv: [process.execPath, cli, ...args],
    bound: "short",
    cwd: work,
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    from: import.meta.url,
  }).then(printed);

/** What a run printed, as a row compares it. */
const verdict = ({ code, lines, stderr }: Printed) => ({ code, lines, stderr });

/** Whether any of `secrets` shows in what the run printed. */
const printedAny = (run: Printed, secrets: readonly string[]) =>
  secrets.filter((secret) => `${run.stdout}${run.stderr}`.includes(secret));

test(
  "the untouched records pass: the c-open archive, the old-client archive with its process-pin cookies, parity.json and the pull request body",
  async () => {
    const copenArchive = pack("copen", copen);
    const oldClientArchive = pack("old-client", oldClient);
    const parityFile = file("parity.json", parity);
    const body = file("pr-body.md", pullRequestBody);
    const run = await check(
      "--forbidden",
      forbidden,
      copenArchive,
      oldClientArchive,
      parityFile,
      body
    );
    expect(verdict(run), said(run)).toEqual({
      code: 0,
      lines: [
        `${copenArchive}: 6 files under the strict rule, no finding`,
        `${oldClientArchive}: 2 files under the strict rule, no finding`,
        `${parityFile}: 1 file under the strict rule, no finding`,
        `${body}: 1 file under the strict rule, no finding`,
      ],
      stderr: "",
    });
  },
  rowLimit("short")
);

test(
  "a bearer token planted in the c-open record's server.log counts under authorization alone, and the token is not printed",
  async () => {
    const bearer = randomBytes(24).toString("base64url");
    const archive = pack("bearer", {
      ...copen,
      "out/press/server.log": `${copen["out/press/server.log"]}time=2026-12-17T10:00:03Z level=DEBUG msg="dispatch: upstream read" Authorization: Bearer ${bearer}\n`,
    });
    const run = await check("--forbidden", forbidden, archive);
    expect({ ...verdict(run), printed: printedAny(run, [bearer]) }, said(run)).toEqual({
      code: 1,
      lines: [`${archive}: 6 files under the strict rule, authorization 1`],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "the deployment origin planted in the c-open record's report.md counts under forbidden alone, also with the archive saved under a name that does not say gzip, and the origin is not printed",
  async () => {
    const archive = pack("origin", {
      ...copen,
      "out/press/report.md": `${copen["out/press/report.md"]}\nProduction read at ${origin}/api/v1/inbox.\n`,
    });
    const renamed = file("origin-artifacts", readFileSync(archive));
    const run = await check("--forbidden", forbidden, archive, renamed);
    expect({ ...verdict(run), printed: printedAny(run, [origin]) }, said(run)).toEqual({
      code: 1,
      lines: [
        `${archive}: 6 files under the strict rule, forbidden 1`,
        `${renamed}: 6 files under the strict rule, forbidden 1`,
      ],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "a production.md or production.err added to the c-open record counts under production-record, its name read from a pax header or a GNU long-name header",
  async () => {
    const paxArchive = pack(
      "production-md",
      {
        ...copen,
        [`${deepDirectory(260)}/production.md`]: "Inbox open speed condition: pass.\n",
      },
      ["--format=pax", "-czf"]
    );
    const longNameArchive = pack("production-err", {
      ...copen,
      [`${deepDirectory(110)}/production.err`]: "the reader refused its input\n",
    });
    const run = await check("--forbidden", forbidden, paxArchive, longNameArchive);
    expect(verdict(run), said(run)).toEqual({
      code: 1,
      lines: [
        `${paxArchive}: 7 files under the strict rule, production-record 1`,
        `${longNameArchive}: 7 files under the strict rule, production-record 1`,
      ],
      stderr: "",
    });
  },
  rowLimit("short")
);

test(
  "an OAuth token planted in parity.json counts under token alone, and the token is not printed",
  async () => {
    const accessToken = `ya29.${randomBytes(24).toString("hex")}`;
    const parityFile = file(
      "parity.json",
      parity.replace('"build": "candidate"', `"build": "candidate",\n  "reader": "${accessToken}"`)
    );
    const run = await check("--forbidden", forbidden, parityFile);
    expect({ ...verdict(run), printed: printedAny(run, [accessToken]) }, said(run)).toEqual({
      code: 1,
      lines: [`${parityFile}: 1 file under the strict rule, token 1`],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "an OAuth token planted in an old-client attachment counts under token alone, and the token is not printed",
  async () => {
    const githubToken = `gho_${randomBytes(18).toString("hex")}`;
    const archive = pack("old-client-token", {
      ...oldClient,
      [`${attachmentDirectory}/registry-routing.json`]: registryRouting(pinCookies, {
        linked: githubToken,
      }),
    });
    const run = await check("--forbidden", forbidden, archive);
    expect({ ...verdict(run), printed: printedAny(run, [githubToken]) }, said(run)).toEqual({
      code: 1,
      lines: [`${archive}: 2 files under the strict rule, token 1`],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "a session cookie planted beside the process-pin cookies of an old-client record counts under session-cookie, as an attachment's cookie and in a Cookie header",
  async () => {
    const email = Buffer.from("someone@leak-check.example").toString("base64url");
    const session = `2.${email}.4.1798675200000.${randomBytes(32).toString("hex")}`;
    const inAttachment = pack("session-attachment", {
      ...oldClient,
      [`${attachmentDirectory}/registry-routing.json`]: registryRouting([
        ...pinCookies,
        { name: "dsession", value: session, domain: "127.0.0.1", path: "/" },
      ]),
    });
    const inHeader = pack("session-header", {
      ...oldClient,
      "out/old-client/playwright.log": playwrightLog.replace(
        "dispatch-e2e-api=a",
        `dispatch-e2e-api=a; dsession=${session}`
      ),
    });
    const run = await check("--forbidden", forbidden, inAttachment, inHeader);
    expect({ ...verdict(run), printed: printedAny(run, [session]) }, said(run)).toEqual({
      code: 1,
      lines: [
        `${inAttachment}: 2 files under the strict rule, session-cookie 1`,
        `${inHeader}: 2 files under the strict rule, session-cookie 1`,
      ],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "a forbidden string counts in any case and only whole, in a file's text and in a member's name",
  async () => {
    const body = file(
      "pr-body.md",
      `${pullRequestBody}\nAsked ${login.toUpperCase()} to review; ${login}s is another account.\n`
    );
    const archive = pack("object-id", {
      ...copen,
      [`out/press/sizing/${objectId}.json`]: '{"sections":120}\n',
    });
    const run = await check("--forbidden", forbidden, body, archive);
    expect(verdict(run), said(run)).toEqual({
      code: 1,
      lines: [
        `${body}: 1 file under the strict rule, forbidden 1`,
        `${archive}: 7 files under the strict rule, forbidden 1`,
      ],
      stderr: "",
    });
  },
  rowLimit("short")
);

test(
  "the deployment origin planted in a Playwright trace.zip counts under forbidden, read from its inflated entries, whether the trace is an archive's member or an input of its own",
  async () => {
    const clean = pack("trace-clean", {
      ...oldClient,
      [`${attachmentDirectory}/trace.zip`]: trace("http://127.0.0.1:41234/api/v1/inbox"),
    });
    const planted = trace(`${origin}/api/v1/inbox`);
    const archive = pack("trace-origin", {
      ...oldClient,
      [`${attachmentDirectory}/trace.zip`]: planted,
    });
    const alone = file("trace.zip", planted);
    const run = await check("--forbidden", forbidden, clean, archive, alone);
    expect({ ...verdict(run), printed: printedAny(run, [origin]) }, said(run)).toEqual({
      code: 1,
      lines: [
        `${clean}: 3 files under the strict rule, no finding`,
        `${archive}: 3 files under the strict rule, forbidden 1`,
        `${alone}: 1 file under the strict rule, forbidden 1`,
      ],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "a bearer token planted in a gzip attachment counts under authorization, read from the inflated attachment, and a gzip attachment that cannot be inflated exits 2",
  async () => {
    const bearer = randomBytes(24).toString("base64url");
    const attachment = (header: string) =>
      gzipSync(
        `${JSON.stringify({ traceEvents: [{ name: "ResourceSendRequest", args: { header } }] })}\n`
      );
    const clean = pack("gz-clean", {
      ...oldClient,
      [`${attachmentDirectory}/retention-trace-selected.json.gz`]: attachment("Accept: */*"),
    });
    const archive = pack("gz-bearer", {
      ...oldClient,
      [`${attachmentDirectory}/retention-trace-selected.json.gz`]: attachment(
        `Authorization: Bearer ${bearer}`
      ),
    });
    const broken = pack("gz-broken", {
      ...oldClient,
      [`${attachmentDirectory}/retention-trace-control.json.gz`]: Buffer.concat([
        Buffer.from([0x1f, 0x8b]),
        Buffer.from("no deflate stream follows\n"),
      ]),
    });
    const run = await check("--forbidden", forbidden, clean, archive, broken);
    expect(
      {
        code: run.code,
        lines: run.lines,
        unread: run.stderr.startsWith(`${broken}: cannot be read: `),
        printed: printedAny(run, [bearer]),
      },
      said(run)
    ).toEqual({
      code: 2,
      lines: [
        `${clean}: 3 files under the strict rule, no finding`,
        `${archive}: 3 files under the strict rule, authorization 1`,
      ],
      unread: true,
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "the deployment origin counts under forbidden in a stored trace.zip entry, in a zip inside a trace.zip and in a gzip stream inside one",
  async () => {
    const network = `${JSON.stringify({ type: "resource-snapshot", snapshot: { request: { url: `${origin}/api/v1/inbox` } } })}\n`;
    const inTrace = (name: string, content: Uint8Array) =>
      pack(name, { ...oldClient, [`${attachmentDirectory}/trace.zip`]: content });
    const stored = inTrace("zip-stored", zipOf({ "trace.network": network }, { method: 0 }));
    const nestedZip = inTrace(
      "zip-nested",
      zipOf({ "resources/inner.zip": zipOf({ "trace.network": network }) })
    );
    const nestedGzip = inTrace(
      "zip-gzip",
      zipOf({ "resources/network.json.gz": gzipSync(network) })
    );
    const run = await check("--forbidden", forbidden, stored, nestedZip, nestedGzip);
    expect({ ...verdict(run), printed: printedAny(run, [origin]) }, said(run)).toEqual({
      code: 1,
      lines: [
        `${stored}: 3 files under the strict rule, forbidden 1`,
        `${nestedZip}: 3 files under the strict rule, forbidden 1`,
        `${nestedGzip}: 3 files under the strict rule, forbidden 1`,
      ],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

/** A session cookie's signed value naming `who`, in the form Dispatch signs one. */
const signedSession = (who: string) =>
  `2.${Buffer.from(who).toString("base64url")}.0.1800273301331.${randomBytes(32).toString("hex")}`;

/** The records a failed row's trace keeps of a server at `host`: a fetch carrying `session`, that
 *  call's log line, the cookie added for the host, a network entry of the same request, and a
 *  sign-in by a relative URL whose log and result hold the cookie it set, the result naming the
 *  absolute URL. */
function serverRecords(host: string, session: string, call: string): string {
  const url = `http://${host}:41234/api/v1/me/asks/waiting-count`;
  const cookie = { name: "cookie", value: `dsession=${session}` };
  return [
    {
      type: "before",
      callId: `${call}@1`,
      class: "APIRequestContext",
      method: "fetch",
      params: { url, method: "GET", headers: [cookie] },
    },
    { type: "log", callId: `${call}@1`, time: 1, message: `  cookie: dsession=${session}` },
    {
      type: "before",
      callId: `${call}@2`,
      class: "BrowserContext",
      method: "addCookies",
      params: {
        cookies: [
          { name: "dsession", value: session, domain: host.replace(/^\[|\]$/g, ""), path: "/" },
        ],
      },
    },
    { type: "resource-snapshot", snapshot: { request: { url, headers: [cookie] } } },
    {
      type: "before",
      callId: `${call}@3`,
      class: "APIRequestContext",
      method: "fetch",
      params: { url: "/auth/_dev/signin?login=alice", method: "GET" },
    },
    {
      type: "log",
      callId: `${call}@3`,
      time: 2,
      message: `\u2192 GET http://${host}:41234/auth/_dev/signin?login=alice`,
    },
    {
      type: "log",
      callId: `${call}@3`,
      time: 3,
      message: `  set-cookie: dsession=${session}; HttpOnly`,
    },
    {
      type: "after",
      callId: `${call}@3`,
      result: {
        response: {
          url: `http://${host}:41234/auth/_dev/signin?login=alice`,
          status: 302,
          headers: [{ name: "set-cookie", value: `dsession=${session}; HttpOnly` }],
        },
      },
    },
  ]
    .map((record) => `${JSON.stringify(record)}\n`)
    .join("");
}

test(
  "a failed row's trace of the Job's own server at 127.0.0.1, ::1 or localhost counts no session cookie under the loopback-exempt rule, and counts them under the strict rule",
  async () => {
    const records = [
      serverRecords("127.0.0.1", signedSession("alice"), "a"),
      serverRecords("[::1]", signedSession("alice"), "b"),
      serverRecords("localhost", signedSession("bob"), "c"),
    ].join("");
    const archive = pack("own-server", {
      ...oldClient,
      [`${attachmentDirectory}/trace.zip`]: zipOf({
        "0-trace.trace": records,
        "trace.network": "",
      }),
    });
    const exempt = await check("--forbidden", forbidden, "--rule", "loopback-exempt", archive);
    const strict = await check("--forbidden", forbidden, archive);
    expect(
      { exempt: verdict(exempt), strict: verdict(strict) },
      `${said(exempt)}\n${said(strict)}`
    ).toEqual({
      exempt: {
        code: 0,
        lines: [`${archive}: 3 files under the loopback-exempt rule, no finding`],
        stderr: "",
      },
      // Six in each server's records: the fetch's header, its log line, the added cookie, the
      // network entry's header, and the sign-in's log line and result.
      strict: {
        code: 1,
        lines: [`${archive}: 3 files under the strict rule, session-cookie 18`],
        stderr: "",
      },
    });
  },
  rowLimit("short", "short")
);

test(
  "under the loopback-exempt rule a session cookie still counts from another origin, a lookalike host, a console message or the configured login, in a trace.zip and in a gzip attachment",
  async () => {
    const loopbackSession = signedSession("alice");
    // Each server's records hold six session cookies (`serverRecords`); the console message one.
    const cases: [string, string, number][] = [
      ["another origin", serverRecords("lab.example", signedSession("alice"), "o"), 6],
      [
        "a lookalike of 127.0.0.1",
        serverRecords("127.0.0.1.example", signedSession("alice"), "l"),
        6,
      ],
      [
        "a lookalike of localhost",
        serverRecords("localhost.example", signedSession("alice"), "k"),
        6,
      ],
      [
        "the loopback value in a console message",
        `${JSON.stringify({
          type: "console",
          pageId: "page@1",
          messageType: "log",
          text: `dsession=${loopbackSession}`,
          location: { url: "http://127.0.0.1:41234/assets/index.js", lineNumber: 1 },
        })}\n`,
        1,
      ],
      ["the configured login", serverRecords("127.0.0.1", signedSession(login), "g"), 6],
    ];
    const inputs = cases.flatMap(([name, records, count]) =>
      [
        pack(`${name.replaceAll(" ", "-")}-zip`, {
          ...oldClient,
          [`${attachmentDirectory}/trace.zip`]: zipOf({ "0-trace.trace": records }),
        }),
        pack(`${name.replaceAll(" ", "-")}-gz`, {
          ...oldClient,
          [`${attachmentDirectory}/trace-records.jsonl.gz`]: gzipSync(records),
        }),
      ].map((input) => ({ input, count }))
    );
    const run = await check(
      "--forbidden",
      forbidden,
      "--rule",
      "loopback-exempt",
      ...inputs.map(({ input }) => input)
    );
    expect(verdict(run), said(run)).toEqual({
      code: 1,
      lines: inputs.map(
        ({ input, count }) =>
          `${input}: 3 files under the loopback-exempt rule, session-cookie ${count}`
      ),
      stderr: "",
    });
  },
  rowLimit("short")
);

/** One call's records in a trace: a relative sign-in whose log names `hops` and whose result names
 *  `resolved` (none where it is undefined), each log and result holding the cookie it set. */
function signInCall(
  session: string,
  hops: readonly string[],
  resolved: string | undefined
): string {
  const setCookie = `dsession=${session}; HttpOnly`;
  return [
    {
      type: "before",
      callId: "s@1",
      class: "APIRequestContext",
      method: "fetch",
      params: {
        url: "/auth/_dev/signin?login=alice",
        method: "GET",
        headers: [{ name: "cookie", value: `dsession=${session}` }],
      },
    },
    ...hops.map((url, time) => ({
      type: "log",
      callId: "s@1",
      time,
      message: `\u2192 GET ${url}`,
    })),
    ...(resolved === undefined
      ? []
      : [
          { type: "log", callId: "s@1", time: 9, message: `  set-cookie: ${setCookie}` },
          {
            type: "after",
            callId: "s@1",
            result: {
              response: { url: resolved, headers: [{ name: "set-cookie", value: setCookie }] },
            },
          },
        ]),
  ]
    .map((record) => `${JSON.stringify(record)}\n`)
    .join("");
}

test(
  "under the loopback-exempt rule a call is the Job's own server's by every URL it resolved: a relative sign-in that reached loopback alone counts nothing, and one whose result or redirect left it, or that resolved nothing, counts each cookie",
  async () => {
    const session = signedSession("alice");
    const own = "http://127.0.0.1:41234/auth/_dev/signin?login=alice";
    // Each finished call holds three cookies (its request's, its log's set-cookie, its result's);
    // the unfinished one holds its request's alone.
    const cases: [string, string, string][] = [
      ["relative to loopback", signInCall(session, [own], own), "no finding"],
      [
        "relative to another origin",
        signInCall(session, [own], "https://lab.example/auth/_dev/signin?login=alice"),
        "session-cookie 3",
      ],
      [
        "loopback redirected off it",
        signInCall(session, [own, "https://lab.example/"], own),
        "session-cookie 3",
      ],
      ["relative and never resolved", signInCall(session, [], undefined), "session-cookie 1"],
    ];
    const inputs = cases.map(([name, records, counts]) => ({
      input: pack(name.replaceAll(" ", "-"), {
        ...oldClient,
        [`${attachmentDirectory}/trace.zip`]: zipOf({ "0-trace.trace": records }),
      }),
      counts,
    }));
    const run = await check(
      "--forbidden",
      forbidden,
      "--rule",
      "loopback-exempt",
      ...inputs.map(({ input }) => input)
    );
    expect(verdict(run), said(run)).toEqual({
      code: 1,
      lines: inputs.map(
        ({ input, counts }) => `${input}: 3 files under the loopback-exempt rule, ${counts}`
      ),
      stderr: "",
    });
  },
  rowLimit("short")
);

test(
  "in the Job's own server's records the loopback-exempt rule still counts every other rule: a token in a loopback fetch's header counts under token",
  async () => {
    const token = `ya29.${randomBytes(24).toString("base64url")}`;
    const records = serverRecords("127.0.0.1", signedSession("alice"), "t").replace(
      '"name":"cookie"',
      `"name":"x-goog-token","value":"${token}"},{"name":"cookie"`
    );
    const archive = pack("own-server-token", {
      ...oldClient,
      [`${attachmentDirectory}/trace.zip`]: zipOf({ "0-trace.trace": records }),
    });
    const run = await check("--forbidden", forbidden, "--rule", "loopback-exempt", archive);
    expect({ ...verdict(run), printed: printedAny(run, [token]) }, said(run)).toEqual({
      code: 1,
      lines: [`${archive}: 3 files under the loopback-exempt rule, token 1`],
      stderr: "",
      printed: [],
    });
  },
  rowLimit("short")
);

test(
  "a trace.zip it cannot read whole exits 2, named on stderr with its reason: an encrypted entry, a zip64 size or another compression method",
  async () => {
    const network = `${JSON.stringify({ type: "resource-snapshot" })}\n`;
    const archives = [{ flags: 1 }, { zip64: true }, { method: 12 }].map((form, index) =>
      pack(`zip-refused-${index}`, {
        ...oldClient,
        [`${attachmentDirectory}/trace.zip`]: zipOf({ "trace.network": network }, form),
      })
    );
    const run = await check("--forbidden", forbidden, ...archives);
    expect(
      {
        code: run.code,
        lines: run.lines,
        refused: run.stderr
          .split("\n")
          .filter((line) => line !== "")
          .map((line) => line.split(": cannot be read: ")),
      },
      said(run)
    ).toEqual({
      code: 2,
      lines: [],
      refused: [
        [archives[0], "the zip entry at byte 0 is encrypted"],
        [archives[1], "the zip archive is a zip64 archive"],
        [archives[2], "the zip entry at byte 0 is compressed by method 12"],
      ],
    });
  },
  rowLimit("short")
);

test(
  "an input that cannot be read exits 2 and is named on stderr without its content, and the inputs read still print their counts",
  async () => {
    const missing = join(work, "no-such-artifacts.tar.gz");
    const notGzip = file("not-gzip.tar.gz", "the text of no archive\n");
    const notTar = file("not-tar.tar.gz", gzipSync("the text of no tar archive\n"));
    const plainTar = pack("truncated", copen, ["-cf"], "tar");
    const truncated = file("truncated.tar.gz", gzipSync(readFileSync(plainTar).subarray(0, 600)));
    const readable = pack("readable", copen);
    const run = await check(
      "--forbidden",
      forbidden,
      missing,
      notGzip,
      notTar,
      truncated,
      readable
    );
    expect(
      {
        code: run.code,
        lines: run.lines,
        named: run.stderr
          .split("\n")
          .filter((line) => line !== "")
          .map((line) => line.slice(0, line.indexOf(": cannot be read: "))),
        content: run.stderr.includes("the text of no"),
      },
      said(run)
    ).toEqual({
      code: 2,
      lines: [`${readable}: 6 files under the strict rule, no finding`],
      named: [missing, notGzip, notTar, truncated],
      content: false,
    });
  },
  rowLimit("short")
);

test(
  "the command line is refused with exit 2 without --forbidden or an input, and so is a forbidden file that is missing, empty or inside the repository",
  async () => {
    const archive = pack("refused", copen);
    const empty = file("empty-forbidden.txt", "\n\n");
    const refusals: [readonly string[], string][] = [
      [[archive], "usage:"],
      [["--forbidden", forbidden], "usage:"],
      [["--forbidden", join(work, "no-such-forbidden.txt"), archive], "the forbidden file"],
      [["--forbidden", empty, archive], "the forbidden file"],
      [["--forbidden", cli, archive], "the forbidden file"],
      [["--forbidden", forbidden, "--rule", "lenient", archive], "usage:"],
    ];
    const answers = [];
    for (const [args, starts] of refusals) {
      const run = await check(...args);
      answers.push({ code: run.code, stdout: run.stdout, refused: run.stderr.startsWith(starts) });
    }
    expect(answers).toEqual(refusals.map(() => ({ code: 2, stdout: "", refused: true })));
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);
