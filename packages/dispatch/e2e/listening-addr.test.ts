import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const directories = temporaryDirectories("listening-addr");
const library = fileURLToPath(new URL("./acceptance/lib-baseline.sh", import.meta.url));
const prioritiesLook = fileURLToPath(
  new URL("./acceptance/priorities-production.sh", import.meta.url)
);

const forms = ["text", "slog-json", "json"] as const;
type Form = (typeof forms)[number];

const captured = (form: Form) =>
  fileURLToPath(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url));

function listeningAddr(log: string) {
  const run = Bun.spawnSync(
    [
      "bash",
      "-c",
      'source "$1"; if listening_addr "$2"; then echo found; else echo none; fi',
      "listening-addr",
      library,
      log,
    ],
    { stderr: "pipe", stdout: "pipe" }
  );
  return {
    code: run.exitCode,
    lines: run.stdout
      .toString()
      .split("\n")
      .filter((line) => line !== ""),
    stderr: run.stderr.toString(),
  };
}

test("the listening address reads all three forms", () => {
  for (const [form, address] of [
    ["text", "127.0.0.1:17431"],
    ["slog-json", "127.0.0.1:17431"],
    ["json", "127.0.0.1:17432"],
  ] as const) {
    const looked = listeningAddr(captured(form));
    expect(looked.code, looked.stderr).toBe(0);
    expect(looked.lines, form).toEqual([address, "found"]);
  }
});

test("no address is read from another message, a JSON line still being written or a missing log", () => {
  const log = join(directories(), "near.log");
  writeFileSync(
    log,
    [
      'time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: listening soon" addr=127.0.0.1:1',
      '{"time":"2026-12-18T17:50:20.86Z","level":"INFO","msg":"dispatch: listening soon","addr":"127.0.0.1:4"}',
      '{"time":"2026-12-18T17:50:20.86Z","level":"INFO","msg":"dispatch: listening","addr":"127.0.0.1:5"',
      '{"time":"2026-12-18T17:51:17.021222846Z","severity":"INFO","message":"dispatch: listening again","addr":"127.0.0.1:2"}',
      '{"time":"2026-12-18T17:51:17.021222846Z","severity":"INFO","message":"dispatch: listening","addr":"127.0.0.1:3"',
    ].join("\n")
  );
  for (const path of [log, join(directories(), "absent.log")]) {
    const looked = listeningAddr(path);
    expect(looked.code, looked.stderr).toBe(0);
    expect(looked.lines, path).toEqual(["none"]);
  }
});

test("no address but 127.0.0.1 with a numeric port is read, in any form", () => {
  const log = join(directories(), "elsewhere.log");
  const read = forms.flatMap((form) => {
    const lines = readFileSync(captured(form), "utf8");
    return [
      "0.0.0.0:8766",
      "10.0.0.1:8766",
      "127.0.0.2:8766",
      "example.com:8766",
      "x127.0.0.1:8766",
      "127.0.0.1:http",
      "127.0.0.1:8766x",
    ].flatMap((address) => {
      writeFileSync(log, lines.replace(/127\.0\.0\.1:\d+/, address));
      const looked = listeningAddr(log);
      expect(looked.code, looked.stderr).toBe(0);
      return looked.lines[0] === "none" ? [] : [`${form}: ${looked.lines.join(" ")}`];
    });
  });
  expect(read).toEqual([]);
});

const priorityReads: Record<Form, { agent: string; line: string }> = {
  text: {
    agent: ' user_agent=""',
    line: 'time=2026-12-18T17:50:21.603Z level=INFO msg="dispatch: request" method=GET route=/api/v1/priorities path=/api/v1/priorities caller_kind=shared-token caller="" host=127.0.0.1:17431 address=127.0.0.1 peer=127.0.0.1 user_agent="" status=200 elapsed_ms=7 bytes=4096 db_ms=0 db_calls=0 db_wait_ms=0 roster_wait_ms=0',
  },
  "slog-json": {
    agent: '"user_agent":"",',
    line: '{"time":"2026-12-18T17:50:21.603Z","level":"INFO","msg":"dispatch: request","method":"GET","route":"/api/v1/priorities","path":"/api/v1/priorities","caller_kind":"shared-token","caller":"","host":"127.0.0.1:17431","address":"127.0.0.1","peer":"127.0.0.1","user_agent":"","status":200,"elapsed_ms":7,"bytes":4096,"db_ms":0,"db_calls":0,"db_wait_ms":0,"roster_wait_ms":0}',
  },
  json: {
    agent: '"user_agent":"",',
    line: '{"time":"2026-12-18T17:50:21.603Z","message":"dispatch: request","method":"GET","route":"/api/v1/priorities","path":"/api/v1/priorities","caller_kind":"shared-token","caller":"","host":"127.0.0.1:17432","address":"127.0.0.1","peer":"127.0.0.1","user_agent":"","status":200,"elapsed_ms":7,"bytes":4096,"db_ms":0,"db_calls":0,"db_wait_ms":0,"roster_wait_ms":0}',
  },
};

function lookAtPriorities(form: Form, line: string) {
  const root = directories();
  const payload = form === "text" ? { textPayload: line } : { jsonPayload: JSON.parse(line) };
  const answer = join(root, "answer.json");
  writeFileSync(
    answer,
    JSON.stringify([{ ...payload, severity: "INFO", timestamp: "2026-12-18T17:50:21.603Z" }])
  );
  for (const [name, body] of [
    ["gcloud", 'exec cat "$GCLOUD_ANSWER"'],
    ["curl", "exit 1"],
    ["gh", "exit 1"],
  ] as const) {
    writeFileSync(join(root, name), `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  }
  const run = Bun.spawnSync(["bash", prioritiesLook], {
    env: {
      ...process.env,
      DISPATCH_TOKEN: "unused",
      DISPATCH_URL: "http://127.0.0.1:1",
      GCLOUD_ANSWER: answer,
      LOGGING_PROJECT: "acceptance",
      MERGE_SHA: "0".repeat(40),
      PATH: `${root}:${process.env.PATH}`,
      TMPDIR: root,
      WINDOW_START: "2026-12-18T15:00:00Z",
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  return { code: run.exitCode, stderr: run.stderr.toString(), stdout: run.stdout.toString() };
}

test("the priorities look cannot measure a line without its user_agent, in any form", () => {
  const looks = forms.map((form) => {
    const { agent, line } = priorityReads[form];
    const { code, stderr } = lookAtPriorities(form, line.replace(agent, ""));
    return { code, form, named: stderr.includes("user_agent") };
  });
  expect(looks).toEqual([
    { code: 2, form: "text", named: true },
    { code: 2, form: "slog-json", named: true },
    { code: 2, form: "json", named: true },
  ]);
});

test("the priorities look counts a line with an empty user_agent as a person's read, in any form", () => {
  for (const form of forms) {
    const looked = lookAtPriorities(form, priorityReads[form].line);
    expect(looked.code, looked.stderr).toBe(3);
    expect(looked.stdout, form).toContain("the full read: p90 7 ms over 1 reads, at most 200 ms\n");
  }
});
