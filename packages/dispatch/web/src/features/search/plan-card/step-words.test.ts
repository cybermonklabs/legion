import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { didWords, type RunStep, stepKind } from "./step-words";

const SERVER_STEP_WORDS = readFileSync(
  new URL("../../../../../../envoy/going/question/question.go", import.meta.url),
  "utf8"
);

function serverStepVerbs(source: string): readonly string[] {
  const declared = /var stepVerbs = \[\]stepVerb\{([\s\S]*?)\n\}/u.exec(source)?.[1] ?? "";
  return [...declared.matchAll(/\{"[a-z]+", "([A-Z][a-z]+)", "([A-Z][a-z]+)"\}/gu)].flatMap(
    ([, past, running]) => [past ?? "", running ?? ""]
  );
}

function done(label: string): RunStep {
  return {
    count: undefined,
    failed: undefined,
    kind: stepKind(label, undefined),
    label,
    noun: undefined,
  };
}

test("every verb the server opens a step with has a kind of its own, so none folds into other steps", () => {
  const verbs = serverStepVerbs(SERVER_STEP_WORDS);
  expect(verbs.length).toBeGreaterThanOrEqual(20);
  expect(verbs.filter((verb) => stepKind(`${verb} DEMO-1`, undefined) === "other")).toEqual([]);
  expect(
    serverStepVerbs(
      SERVER_STEP_WORDS.replace('{"read", "Read", "Reading"}', '{"mull", "Mulled", "Mulling"}')
    )
  ).toContain("Mulled");
  expect(stepKind("Mulled DEMO-1", undefined)).toBe("other");
});

test("the fold names the checks, the drafts and what the run found", () => {
  const steps = [
    "Checked 3 issues in DEMO",
    "Found DEMO-5 under DEMO-1 with the same title",
    "Wrote the title of the new issue",
    "Took 2 titles as the words give them",
  ].map(done);

  expect(didWords(steps)).toEqual(["searched twice", "wrote 2 drafts"]);
  expect(didWords([done("Mulled DEMO-1")])).toEqual(["did 1 other step"]);
});
