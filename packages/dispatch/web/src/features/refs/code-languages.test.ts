import { expect, test } from "bun:test";

import { fileLanguage } from "./code-languages";

test("a file's language is the one the highlighter reads its extension as, or none", () => {
  expect(fileLanguage("src/main.go")).toBe("go");
  expect(fileLanguage("web/App.tsx")).toBe("typescript");
  expect(fileLanguage("include/a.h")).toBe("c");
  expect(fileLanguage("theories/Lists.v")).toBe("coq");
  expect(fileLanguage("README.md")).toBe("md");
  expect(fileLanguage("Makefile")).toBe("");
  expect(fileLanguage(".gitignore")).toBe("");
  expect(fileLanguage("data.unknown")).toBe("");
});
