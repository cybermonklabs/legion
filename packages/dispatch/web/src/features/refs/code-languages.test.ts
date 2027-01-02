import { expect, test } from "bun:test";

import { codeLanguage, fileLanguage } from "./code-languages";

test("a file's language is the one the highlighter reads its extension as, or none", () => {
  expect(fileLanguage("src/main.go")).toBe("go");
  expect(fileLanguage("web/App.tsx")).toBe("javascript");
  expect(fileLanguage("include/a.h")).toBe("c");
  expect(fileLanguage("theories/Lists.v")).toBe("coq");
  expect(fileLanguage("README.md")).toBe("markdown");
  expect(fileLanguage("Makefile")).toBeUndefined();
  expect(fileLanguage(".gitignore")).toBeUndefined();
  expect(fileLanguage("data.unknown")).toBeUndefined();
});

test("a file extension that is no fence name colours no fence", () => {
  expect(codeLanguage("v")).toBeUndefined();
  expect(codeLanguage("hpp")).toBeUndefined();
});
