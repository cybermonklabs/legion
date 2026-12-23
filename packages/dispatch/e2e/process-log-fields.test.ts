/** `processLogFields` of `e2e/process-control.ts`, through which the two-process rows read the lines
 *  of Dispatch A, this tree's build: the registration `deregisterKilledProcess` names and the
 *  refusals `refusalLogLines` selects. This tree's server writes slog's text, and its writers with
 *  handlers of their own slog's JSON, so it reads every form: the lines captured from two local
 *  starts (`fixtures/dispatch-listening`), `text.stderr` of a build whose default handler is slog's
 *  text handler and `json.stderr` of one that logs through logging.NewCloudHandler, and
 *  `slogJson`, the text start's registration and listening lines, each line's record (its time,
 *  level, message and attributes) written through `slog.NewJSONHandler(os.Stdout, nil).Handle` by
 *  a throwaway program run with `go run`. */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { processLogFields } from "./process-control";

const captured = (form: "json" | "text") =>
  readFileSync(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line !== "");
const slogJson = [
  '{"time":"2026-12-18T17:50:20.86Z","level":"INFO","msg":"dispatch: registered this server process","instance":"360808f3-3ade-4a75-9df4-234061a9fb59"}',
  '{"time":"2026-12-18T17:50:20.86Z","level":"INFO","msg":"dispatch: listening","addr":"127.0.0.1:17431","since_start_ms":40795}',
];

test("a process log line is read in each form this tree's server writes", () => {
  const [registered, listening] = captured("json").map(processLogFields);
  expect(registered).toEqual({
    instance: "689c0eef-010c-4d89-b6b3-5fc8aecb2849",
    message: "dispatch: registered this server process",
    severity: "INFO",
    time: "2026-12-18T17:51:17.021144496Z",
  });
  expect(listening?.addr).toBe("127.0.0.1:17432");

  const [textRegistered, textListening] = captured("text").map(processLogFields);
  const [slogRegistered, slogListening] = slogJson.map(processLogFields);
  expect(textRegistered).toEqual({
    instance: "360808f3-3ade-4a75-9df4-234061a9fb59",
    message: "dispatch: registered this server process",
    severity: "INFO",
    time: "2026-12-18T17:50:20.860Z",
  });
  // slog's JSON handler writes the time with no trailing zero of its fraction.
  expect(slogRegistered).toEqual({ ...textRegistered, time: "2026-12-18T17:50:20.86Z" });
  expect(textListening?.addr).toBe("127.0.0.1:17431");
  expect(slogListening).toMatchObject({ addr: textListening?.addr, since_start_ms: 40795 });
});

test("a JSON value that is no object, a line of no form and a line still being written are no fields", () => {
  const json = captured("json");
  for (const line of [
    "[1]",
    '"dispatch: listening"',
    '{"time":"2026-12-18T17:51:17Z","level":"INFO"}',
    "  ✓  1 [chromium] › e2e/doc-links.e2e.ts › a row",
    'time=2026-12-18T17:50:20.860Z level=INFO msg="dispatch: listening"x addr=127.0.0.1:17431 since_start_ms=40795',
    'time=2026-12-18T17:51:17Z level=INFO msg=other addr=127.0.0.1:1 msg="dispatch: listening"',
    'time=2026-12-18T17:51:17Z level=INFO msg="dispatch: listening" trace_id=first trace_id=second',
    json[0]?.slice(0, -1) ?? "",
    slogJson[0]?.slice(0, -1) ?? "",
    "",
  ]) {
    expect(processLogFields(line), line).toBeUndefined();
  }
});
