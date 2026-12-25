import { describe, expect, test } from "bun:test";
import { jsonErrorPosition } from "../json-position";

describe("jsonErrorPosition", () => {
  test("JSON has no position", () => {
    for (const text of [
      "{}",
      " [ ] ",
      '{"dispatch": {"enabled": true, "token": "a\\"b"}, "n": [-1.5e3, 0, null, false]}',
      '\n{\n  "envoy": {"natsUrls": ["nats://n:4222"]}\n}\n',
    ]) {
      expect(jsonErrorPosition(text)).toBeUndefined();
    }
  });

  test.each([
    [
      "unquoted value on the second line",
      '{\n  "dispatch": {"token": placeholder}\n}',
      "line 2, column 25",
    ],
    [
      "unquoted value on the first line",
      '{"dispatch": {"token": placeholder}}',
      "line 1, column 24",
    ],
    ["unfinished object", "{", "line 1, column 2"],
    ["trailing comma", '{"a": 1,}', "line 1, column 9"],
    ["text after the object", '{"a": 1} trailing', "line 1, column 10"],
    ["unescaped newline in a string", '{"a": "line\nbreak"}', "line 1, column 12"],
    ["missing colon", '{"a" 1}', "line 1, column 6"],
    ["empty input", "", "line 1, column 1"],
    ["leading zero in a number", "[01]", "line 1, column 3"],
  ] as const)("reports only the position for %s", (_, text, position) => {
    expect(jsonErrorPosition(text)).toBe(position);
  });
});
