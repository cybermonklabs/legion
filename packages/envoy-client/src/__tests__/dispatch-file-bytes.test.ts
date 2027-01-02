import { afterAll, beforeEach, describe, expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { keyedLayer } from "../../test/keyed-layer";
import { runDispatchCli } from "../dispatch-cli";
import { parseCommand } from "../dispatch-command";
import { readFileText } from "../dispatch-file-text";
import { type ByteRefusal, byteRefusal, refusedBytes } from "./byte-refusal";
import { schemaFileFlags } from "./file-flags";
import { asksWhoami, WHOAMI_NO_CUT } from "./whoami-stand-in";

const makeDirectory = temporaryDirectories("dispatch-file-bytes");
const TOKEN = fixtureSecret("dfbytes");

interface Recorded {
  readonly method: string;
  readonly path: string;
  readonly body: unknown;
  readonly bytes: Buffer;
}
const requests: Recorded[] = [];
const contacts: string[] = [];
const receive = keyedLayer(async (request: Request) => {
  const { pathname } = new URL(request.url);
  if (asksWhoami(pathname)) return Response.json(WHOAMI_NO_CUT);
  const bytes = Buffer.from(await request.arrayBuffer());
  const text = bytes.toString("utf8");
  let body: unknown = text === "" ? undefined : text;
  try {
    body = JSON.parse(text);
  } catch {}
  requests.push({ method: request.method, path: pathname, body, bytes });
  if (pathname === "/api/v1/issues/DSP-1/comments" && request.method === "POST") {
    return Response.json({
      id: "comment-1",
      issue_key: "DSP-1",
      advice: { issue_status: "in_progress", session_writes_since_human: 0, your_open_asks: [] },
    });
  }
  return Response.json({ error: `unexpected ${request.method} ${pathname}` }, { status: 500 });
});
const server = Bun.serve({
  port: 0,
  fetch(request) {
    contacts.push(`${request.method} ${new URL(request.url).pathname}`);
    return receive(request);
  },
});
afterAll(() => server.stop(true));

let stateDir = "";
beforeEach(() => {
  requests.length = 0;
  contacts.length = 0;
  stateDir = makeDirectory();
});

const omp = { DISPATCH_HOST: "omp", DISPATCH_SESSION_ID: "ses-1" };

async function run(
  argv: readonly string[],
  extra: Record<string, string | undefined>,
  stdin: Uint8Array
): Promise<{ code: number; stdout: string; stderr: string }> {
  let stdout = "";
  let stderr = "";
  const code = await runDispatchCli(
    argv,
    {
      HOME: stateDir,
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      DISPATCH_TOKEN: TOKEN,
      DISPATCH_STATE_DIR: stateDir,
      ...extra,
    },
    {
      stdout: (text) => {
        stdout += text;
      },
      stderr: (text) => {
        stderr += text;
      },
      readText: (path: string, bound: number) => readFileText(path, bound, () => stdin),
      cwd: stateDir,
    }
  );
  return { code, stdout, stderr };
}

async function refusedAlike(
  argv: readonly string[],
  stdin: Uint8Array,
  stdout: string | ByteRefusal,
  name: string,
  env: Record<string, string | undefined> = omp
): Promise<void> {
  const named = `${name}: ${argv.join(" ")}`;
  contacts.length = 0;
  const dry = await run([...argv, "--dry-run"], env, stdin);
  const shown: { code: number; stdout: string | ByteRefusal; stderr: string } =
    typeof stdout === "string"
      ? dry
      : { ...dry, stdout: byteRefusal(dry.stdout, stdout.field ?? "") };
  expect(shown, named).toEqual({ code: 1, stdout, stderr: "" });
  const call = await run(argv, env, stdin);
  expect(call, named).toEqual(dry);
  expect(contacts, named).toEqual([]);
}

async function commentPostedAsRead(file: string, body: string): Promise<void> {
  writeFileSync(file, body);
  for (const [path, stdin] of [
    [file, Buffer.of()],
    ["-", Buffer.from(body)],
  ] as const) {
    const argv = ["comment", "--issue", "DSP-1", "--body-file", path];
    requests.length = 0;
    const dry = await run([...argv, "--dry-run"], omp, stdin);
    expect(dry, path).toEqual({
      code: 0,
      stdout: `${JSON.stringify({ issue: "DSP-1", body }, null, 2)}\n`,
      stderr: "",
    });
    expect(requests, path).toEqual([]);
    const call = await run(argv, omp, stdin);
    expect(call.code, call.stdout).toBe(0);
    const posted = requests.find((request) => request.path === "/api/v1/issues/DSP-1/comments");
    expect(posted?.body, path).toMatchObject({ body });
  }
}

interface RefusedBytes {
  readonly name: string;
  readonly bytes: Uint8Array;
  readonly stdout: (field: string) => string | ByteRefusal;
}

async function uploadRefusedEveryWay(
  rows: readonly RefusedBytes[],
  env: Record<string, string | undefined> = omp
): Promise<void> {
  const file = join(stateDir, "text");
  const upload = ["artifact", "--issue", "DSP-1", "--name", "notes.md"];
  const utf8 = new TextDecoder("utf-8", { fatal: true });
  for (const row of rows) {
    writeFileSync(file, row.bytes);
    writeFileSync(join(stateDir, "x.md"), row.bytes);
    const inline = row.stdout("content");
    await refusedAlike([...upload, "--content-file", file], Buffer.of(), inline, row.name, env);
    await refusedAlike(UPLOAD, row.bytes, inline, row.name, env);
    let text: string | undefined;
    try {
      text = utf8.decode(row.bytes);
    } catch {}
    if (text !== undefined) {
      await refusedAlike([...upload, "--content", text], Buffer.of(), inline, row.name, env);
    }
    await refusedAlike(
      [...upload, "--path", "x.md"],
      Buffer.of(),
      row.stdout("file"),
      row.name,
      env
    );
  }
}

const UPLOAD = ["artifact", "--issue", "DSP-1", "--name", "notes.md", "--content-file", "-"];
const PAST_DOCUMENT_LIMIT = `# Notes\n\n${"é".repeat(524_288)}\n`;
const DOCUMENT_TOO_LARGE =
  "CAP_EXCEEDED: a markdown document is at most 1 MiB; a larger file is stored as a binary artifact under another content type";

describe("the bytes a -file flag reads, and what Dispatch cannot store", () => {
  // If this test fails because it is brittle, delete it.
  test("a file or stdin holding a byte that is not UTF-8 is refused with Dispatch's INVALID_UTF8 by the dry run as by the call, sending nothing, and UTF-8 reads as before", async () => {
    const file = join(stateDir, "text");
    const refused: { argv: string[]; file?: Buffer; stdin?: Buffer; stdout: ByteRefusal }[] = [
      {
        argv: UPLOAD,
        stdin: Buffer.concat([Buffer.from("\uFEFFé😀 "), Buffer.from([0xff])]),
        stdout: refusedBytes("INVALID_UTF8", "content", 0xff, 6),
      },
      {
        argv: ["comment", "--issue", "DSP-1", "--body-file", file],
        file: Buffer.concat([Buffer.from("Looks good.\n"), Buffer.from([0xff])]),
        stdout: refusedBytes("INVALID_UTF8", "body", 0xff, 13),
      },
      {
        argv: ["message", "--issue", "DSP-1", "--body-file", "-"],
        stdin: Buffer.concat([Buffer.from("ab"), Buffer.from([0xe2, 0x82]), Buffer.from("c")]),
        stdout: refusedBytes("INVALID_UTF8", "body", 0xe2, 3),
      },
    ];
    for (const row of refused) {
      if (row.file !== undefined) writeFileSync(file, row.file);
      await refusedAlike(row.argv, row.stdin ?? Buffer.of(), row.stdout, "not UTF-8");
    }

    await commentPostedAsRead(file, "\uFEFFCafé 😀 naïve\n");
  });

  const utf8WithNulRow: RefusedBytes = {
    name: "UTF-8 holding U+0000",
    bytes: Buffer.from("# Notes\n\nA\u0000B\n"),
    stdout: (field) => refusedBytes("NUL_CHARACTER", field, 0, 11),
  };
  const notUtf8Row: RefusedBytes = {
    name: "a file holding a byte that is not UTF-8",
    bytes: Buffer.concat([Buffer.from("# Notes\n\nA"), Buffer.from([0xff]), Buffer.from("B\n")]),
    stdout: (field) => refusedBytes("INVALID_UTF8", field, 0xff, 11),
  };

  // If this test fails because it is brittle, delete it.
  test("an upload's bytes from --content-file, stdin, inline --content or a markdown --path file are refused alike, the size first, then the first U+0000 or byte that is not UTF-8, by the dry run as by the call, sending nothing", async () => {
    const nulFirst = Buffer.from([0x41, 0x00, 0x42, 0xff]);
    await uploadRefusedEveryWay([
      {
        name: "a file holding U+0000 before a byte that is not UTF-8",
        bytes: nulFirst,
        stdout: (field) => refusedBytes("NUL_CHARACTER", field, 0, 2),
      },
      {
        name: "a file past the bytes one document holds holding a byte that is not UTF-8",
        bytes: Buffer.concat([
          Buffer.from("# Notes\n\nA"),
          Buffer.from([0xff]),
          Buffer.alloc(1_048_576, "word "),
        ]),
        stdout: () => `${DOCUMENT_TOO_LARGE}\n`,
      },
      notUtf8Row,
      utf8WithNulRow,
    ]);

    const file = join(stateDir, "text");
    writeFileSync(file, nulFirst);
    const comment = ["comment", "--issue", "DSP-1", "--body-file", file];
    await refusedAlike(
      comment,
      Buffer.of(),
      refusedBytes("NUL_CHARACTER", "body", 0, 2),
      "a comment"
    );
    const nulInUtf8 = Buffer.from("Looks good.\u0000\n");
    writeFileSync(file, nulInUtf8);
    const atTwelve = refusedBytes("NUL_CHARACTER", "body", 0, 12);
    await refusedAlike(comment, Buffer.of(), atTwelve, "a comment holding U+0000");
    await refusedAlike(
      ["comment", "--issue", "DSP-1", "--body-file", "-"],
      nulInUtf8,
      atTwelve,
      "a comment holding U+0000 from stdin"
    );
  });

  test("with Dispatch off an upload's bytes from --content-file, stdin, inline --content or a markdown --path file are refused alike by the dry run and the call", async () => {
    const off = { ...omp, DISPATCH_URL: undefined, DISPATCH_TOKEN: undefined };
    await uploadRefusedEveryWay(
      [
        utf8WithNulRow,
        {
          name: "a text past the bytes one document holds",
          bytes: Buffer.from(PAST_DOCUMENT_LIMIT),
          stdout: () => `${DOCUMENT_TOO_LARGE}\n`,
        },
        notUtf8Row,
      ],
      off
    );
  });

  test("a NUL in UTF-8 read by any -file flag the tool schemas name is refused before the call, naming its field, but result's --observed-file reads it as U+FFFD and api --body-file keeps it", () => {
    const outcomes: Record<string, unknown> = {};
    const expected: Record<string, unknown> = {};
    for (const { tool, words, field, flag, label } of schemaFileFlags()) {
      const parsed = parseCommand([...words, flag, "-"], {
        readText: (path, bound) => readFileText(path, bound, () => Buffer.from("a\u0000b")),
      });
      outcomes[label] =
        parsed.kind === "unstorable"
          ? { kind: parsed.kind, field: parsed.field, bytes: [...parsed.bytes] }
          : parsed.kind === "call"
            ? { kind: parsed.kind, value: parsed.args[field] }
            : parsed;
      expected[label] =
        tool === "dispatch_result" && field === "observed"
          ? { kind: "call", value: "a\uFFFDb" }
          : tool === "dispatch_api" && field === "body"
            ? { kind: "call", value: "a\u0000b" }
            : { kind: "unstorable", field, bytes: [0x61, 0x00, 0x62] };
    }
    expect(Object.keys(outcomes).length).toBeGreaterThan(250);
    expect(outcomes).toEqual(expected);
  });

  test("stored file flags report bad bytes on stdout before contacting Dispatch", async () => {
    const file = join(stateDir, "bad-text");
    const inputs = [
      [Buffer.of(0x61, 0x00, 0x62), "NUL_CHARACTER", 0],
      [Buffer.of(0x61, 0xff, 0x62), "INVALID_UTF8", 0xff],
    ] as const;
    for (const [bytes, code, byte] of inputs) {
      writeFileSync(file, bytes);
      for (const { words, field, flag, label } of schemaFileFlags()) {
        if (label === "result --observed-file") continue;
        if (label === "api --body-file" && code === "NUL_CHARACTER") continue;
        for (const path of [file, "-"]) {
          const call = await run([...words, flag, path], omp, bytes);
          expect(call.code, label).toBe(1);
          expect(byteRefusal(call.stdout, field), label).toEqual(
            refusedBytes(code, field, byte, 2)
          );
          expect(call.stderr, label).toBe("");
          expect(contacts, label).toEqual([]);
        }
      }
    }
  });

  test("a file holding a NUL in UTF-8 exits 1 with Dispatch's NUL_CHARACTER, dry run and call alike, and sends nothing: a text, a JSON file, an upload's summary, a search query and an upload's content", async () => {
    const file = join(stateDir, "nul.txt");
    const upload = ["artifact", "--issue", "DSP-1", "--name"];
    const rows: [argv: string[], content: string, field: string, character: number][] = [
      [["comment", "--issue", "DSP-1", "--body-file", file], "a\u0000b", "body", 2],
      [
        ["issue", "--project", "DSP", "--title", "T", "--components-json-file", file],
        '["a\u0000b"]',
        "components",
        4,
      ],
      [
        [...upload, "notes.md", "--content", "# A\n", "--summary-file", file],
        "a\u0000b",
        "summary",
        2,
      ],
      [["search", "--query-file", file], "a\u0000b", "query", 2],
      [[...upload, "notes.txt", "--content-file", file], "a\u0000b", "content", 2],
    ];
    const seen: Record<string, unknown> = {};
    const expected: Record<string, unknown> = {};
    for (const [argv, content, field, character] of rows) {
      writeFileSync(file, content);
      contacts.length = 0;
      requests.length = 0;
      const dry = await run([...argv, "--dry-run"], omp, Buffer.of());
      const call = await run(argv, omp, Buffer.of());
      const sent = [...contacts];
      seen[argv.join(" ")] = {
        dry: { ...dry, stdout: byteRefusal(dry.stdout, field) },
        call: { ...call, stdout: byteRefusal(call.stdout, field) },
        sent,
      };
      const refused = {
        code: 1,
        stdout: refusedBytes("NUL_CHARACTER", field, 0, character),
        stderr: "",
      };
      expected[argv.join(" ")] = { dry: refused, call: refused, sent: [] };
    }
    expect(seen).toEqual(expected);
  });

  test("api --body-file sends a NUL in UTF-8 to the route byte for byte, and still refuses a byte that is not UTF-8 before any request", async () => {
    const file = join(stateDir, "body.json");
    const argv = ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/comments"];
    const sent = Buffer.from('{"body":"a\u0000b"}');
    writeFileSync(file, sent);
    const call = await run([...argv, "--body-file", file], omp, Buffer.of());
    const posted = requests.filter(({ path }) => path === "/api/v1/issues/DSP-1/comments");
    expect({ code: call.code, posted: posted.map(({ bytes }) => [...bytes]) }).toEqual({
      code: 0,
      posted: [[...sent]],
    });
    contacts.length = 0;

    writeFileSync(
      file,
      Buffer.concat([Buffer.from('{"body":"a'), Buffer.from([0xff]), Buffer.from('"}')])
    );
    await refusedAlike(
      [...argv, "--body-file", file],
      Buffer.of(),
      refusedBytes("INVALID_UTF8", "body", 0xff, 11),
      "an api body that is not UTF-8"
    );
  });

  test("api --body-file reports the first malformed byte at its UTF-16 position", async () => {
    const file = join(stateDir, "mixed-body.json");
    const argv = ["api", "--method", "POST", "--path", "/api/v1/issues/DSP-1/comments"];
    const rows = [
      [Buffer.from([0x61, 0x00, 0x62, 0xff]), 0xff, 4],
      [Buffer.concat([Buffer.from("é\u0000b"), Buffer.of(0xff, 0xfe)]), 0xff, 4],
      [Buffer.concat([Buffer.from("😀\u0000b"), Buffer.of(0xfe, 0xff)]), 0xfe, 5],
      [Buffer.concat([Buffer.from('{"a":"x'), Buffer.of(0xe2, 0x82)]), 0xe2, 8],
    ] as const;
    for (const [bytes, byte, character] of rows) {
      writeFileSync(file, bytes);
      for (const path of [file, "-"]) {
        const call = await run([...argv, "--body-file", path], omp, bytes);
        expect(call.code).toBe(1);
        expect(byteRefusal(call.stdout, "body")).toEqual(
          refusedBytes("INVALID_UTF8", "body", byte, character)
        );
        expect(call.stderr).toBe("");
        expect(contacts).toEqual([]);
      }
    }
  });
});
