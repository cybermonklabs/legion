/** The report e2e/harness-start.ts and e2e/served-addresses.e2e.ts read a Dispatch server's port
 *  from, over the lines a server wrote at a local start of one tree built twice: once with the
 *  slog text handler an earlier build writes, once with the JSON handler this tree writes. */
import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { dispatchListening } from "../harness-listeners";

const captured = (form: "text" | "json") =>
  readFileSync(new URL(`./fixtures/dispatch-listening/${form}.stderr`, import.meta.url), "utf8")
    .split("\n")
    .filter((line) => line !== "");

/** The port of the first line the report reads one of, as e2e/harness-start.ts reads it. */
function reportedPort(lines: readonly string[]): number | undefined {
  for (const line of lines) {
    const port = dispatchListening(line);
    if (port !== undefined) return port;
  }
  return undefined;
}

describe("the Dispatch server's listening report", () => {
  test("the listening report reads the text and the JSON line", () => {
    expect(reportedPort(captured("text"))).toBe(17431);
    expect(reportedPort(captured("json"))).toBe(17432);
  });

  test("it passes over another message and another address in either form", () => {
    const listening = [...captured("text"), ...captured("json")].filter(
      (line) => reportedPort([line]) !== undefined
    );
    expect(listening).toHaveLength(2);
    const nearMisses = listening.flatMap((line) => [
      line.replace("dispatch: listening", "dispatch: listening soon"),
      line.replace("127.0.0.1:", "127.0.0.2:"),
    ]);
    expect(nearMisses.filter((line) => reportedPort([line]) !== undefined)).toEqual([]);
  });

  test("it reads no port of a JSON line still being written, cut inside its address", () => {
    const [listening = ""] = captured("json").filter((line) =>
      line.includes("dispatch: listening")
    );
    const cut = listening.slice(0, listening.indexOf("17432") + 4);
    expect(reportedPort([cut])).toBeUndefined();
    expect(reportedPort([cut, listening])).toBe(17432);
  });
});
