import { expect, test } from "bun:test";
import { transcriptSources } from "./transcript-sources";

const chain = (count: number): string[] =>
  Array.from({ length: count }, (_, index) => `session-${index + 1}`);

test("a complete list of no session says none, which an incomplete one never does", () => {
  expect(transcriptSources([], true)).toEqual({ kind: "none" });
  expect(transcriptSources([], false)).toEqual({ kind: "incomplete", sessions: [] });
});

test("the sessions keep their order, nearest first, each named once", () => {
  expect(transcriptSources(["parent", "root", "parent"], true)).toEqual({
    kind: "sessions",
    sessions: ["parent", "root"],
  });
  expect(transcriptSources(["parent"], false)).toEqual({
    kind: "incomplete",
    sessions: ["parent"],
  });
});

test("a chain past 100 sessions names the nearest 100 and is no complete list", () => {
  expect(transcriptSources(chain(100), true)).toEqual({ kind: "sessions", sessions: chain(100) });
  expect(transcriptSources(chain(101), true)).toEqual({
    kind: "incomplete",
    sessions: chain(100),
  });
});

test("an id that is empty or past 200 characters is left out, and the list says it lacks one", () => {
  const longest = "s".repeat(200);
  expect(transcriptSources([longest], true)).toEqual({ kind: "sessions", sessions: [longest] });
  for (const id of ["", "s".repeat(201)]) {
    expect(transcriptSources(["parent", id, "root"], true)).toEqual({
      kind: "incomplete",
      sessions: ["parent", "root"],
    });
  }
});
