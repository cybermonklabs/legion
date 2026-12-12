import { createIssueArtifact } from "../../api";
import { wordsAtLength } from "./shape";

export const LONG_CHECK_CHARACTERS = 89_123;
export const LONG_CHECK_WORD_CHARACTERS = 42_720;

/** Directive attributes are not part of the 42,720 characters the reader reads. */
export function longCheck(serves: string) {
  const words = wordsAtLength(LONG_CHECK_WORD_CHARACTERS, "AMBER CHECK HEAD", "ZINNIA CHECK TAIL");
  const prefix = `:::check{#c-long serves="${serves}" surface="browser" when="before_merge" run="`;
  const suffix = `"}\n${words}\n:::\n`;
  const run = "x".repeat(LONG_CHECK_CHARACTERS - prefix.length - suffix.length);
  const markdown = `${prefix}${run}${suffix}`;
  return { attributes: { run, serves, surface: "browser", when: "before_merge" }, markdown, words };
}

export async function seedLongCheck(key: string) {
  const shape = longCheck(`dispatch://${key}/spec#b-r-one`);
  const created = await createIssueArtifact(key, {
    content: shape.markdown,
    name: "verification.md",
  });
  return { ...shape, artifact: created.artifact, key };
}
