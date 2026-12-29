import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { dispatchListening } from "./harness-listeners";

const captured = (form: "text" | "slog-json" | "json") =>
  readFileSync(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line !== "");

function reportedPort(lines: readonly string[]): number | undefined {
  for (const line of lines) {
    const port = dispatchListening(line);
    if (port !== undefined) return port;
  }
  return undefined;
}

describe("the Dispatch server's listening report", () => {
  test("the listening report reads all three forms", () => {
    expect(reportedPort(captured("text"))).toBe(17431);
    expect(reportedPort(captured("slog-json"))).toBe(17431);
    expect(reportedPort(captured("json"))).toBe(17432);
  });

  test("it passes over another message and another address in all three forms", () => {
    const listening = [...captured("text"), ...captured("slog-json"), ...captured("json")].filter(
      (line) => reportedPort([line]) !== undefined
    );
    expect(listening).toHaveLength(3);
    const nearMisses = [
      ...listening.flatMap((line) => [
        line.replace("dispatch: listening", "dispatch: listening soon"),
        line.replace("127.0.0.1:", "127.0.0.2:"),
      ]),
      'time=2026-12-18T17:51:17Z level=INFO msg=other addr=127.0.0.1:1 msg="dispatch: listening"',
      'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" addr=127.0.0.1:1 trace_id=first trace_id=second',
    ];
    expect(nearMisses.filter((line) => reportedPort([line]) !== undefined)).toEqual([]);
  });

  test("it reads no port of a JSON line still being written, cut inside its address", () => {
    for (const [form, port] of [
      ["slog-json", 17431],
      ["json", 17432],
    ] as const) {
      const [listening = ""] = captured(form).filter((line) =>
        line.includes("dispatch: listening")
      );
      const cut = listening.slice(0, listening.indexOf(String(port)) + 4);
      expect(reportedPort([cut]), form).toBeUndefined();
      expect(reportedPort([cut, listening]), form).toBe(port);
    }
  });
});
