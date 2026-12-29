import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const directories = temporaryDirectories("listening-addr");
const library = fileURLToPath(new URL("./acceptance/lib-baseline.sh", import.meta.url));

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
