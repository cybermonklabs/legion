/** `processLogFields` of `e2e/process-control.ts`, through which the two-process rows read the lines
 *  of Dispatch A, this tree's build: the registration `deregisterKilledProcess` names and the
 *  refusals `refusalLogLines` selects. It reads the JSON line this tree's server writes, captured
 *  from a local start (`fixtures/dispatch-listening`), and no line of the text form. */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { processLogFields } from "../process-control";

const captured = (form: "json" | "text") =>
  readFileSync(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line !== "");

test("a process log line is read as the JSON object this tree's server writes", () => {
  const [registered, listening] = captured("json").map(processLogFields);
  expect(registered).toEqual({
    instance: "689c0eef-010c-4d89-b6b3-5fc8aecb2849",
    message: "dispatch: registered this server process",
    severity: "INFO",
    time: "2026-12-18T17:51:17.021144496Z",
  });
  expect(listening?.addr).toBe("127.0.0.1:17432");
});

test("a text line, a JSON value that is no object and a line still being written are no fields", () => {
  const text = captured("text");
  const json = captured("json");
  for (const line of [...text, "[1]", '"dispatch: listening"', json[0]?.slice(0, -1) ?? "", ""]) {
    expect(processLogFields(line), line).toBeUndefined();
  }
});
