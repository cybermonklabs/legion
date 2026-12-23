/** The corpus of widened typed blocks the browser rows seed and read: a requirement, a check, a
 *  plan task and a reading whose children keep `block+` and break their type's `paragraph+`, one
 *  file per type and shape, in pmdoc's `testdata/corpus-display` as `typed-kinds.ts` reads it. A
 *  spec reads a file inside its row, never at module level: the harness's default listing loads
 *  every spec module, and its Bazel data holds no file of pmdoc's corpus. The web suites'
 *  `web/src/__tests__/content-shapes.ts` cannot be imported here, since it imports the web build's
 *  JSON schema, which Playwright's loader takes only with an import attribute. */
import { readdirSync, readFileSync, statSync } from "node:fs";
import { answerAsk, editArtifact, getIssue } from "./api";
import { expect } from "./test";

/** The one place the browser rows read the corpus from. */
const CONTENT_SHAPES_CORPUS = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/corpus-display/",
  import.meta.url
);

/** The corpus file of `type` holding `shape`. */
export function corpusMarkdown(type: string, shape: string): string {
  return readFileSync(
    new URL(`content-versions-${type}-${shape}.md`, CONTENT_SHAPES_CORPUS),
    "utf8"
  );
}

/** The corpus file holding the most bytes, by its name, and its text: the largest document of the
 *  corpus, for a row that records what a page holding it costs. */
export function largestCorpusFile(): { readonly name: string; readonly markdown: string } {
  const [largest] = readdirSync(CONTENT_SHAPES_CORPUS)
    .filter((name) => name.startsWith("content-versions-") && name.endsWith(".md"))
    .map((name) => ({ name, size: statSync(new URL(name, CONTENT_SHAPES_CORPUS)).size }))
    .sort((a, b) => b.size - a.size || a.name.localeCompare(b.name));
  if (largest === undefined) throw new Error("the corpus holds no content-versions file");
  return {
    markdown: readFileSync(new URL(largest.name, CONTENT_SHAPES_CORPUS), "utf8"),
    name: largest.name,
  };
}

/** A reading that stands in an ask, and the block id of that ask. */
export interface AskReading {
  readonly ask: string;
  readonly markdown: string;
}

/** `markdown` without the readings that stand in an ask, and those readings. Dispatch refuses a
 *  reading in an ask that no person has answered, so a row writes the document without them and
 *  adds them once each ask is answered (`answerAndAddReadings`). */
export function withoutAskReadings(markdown: string): {
  readonly markdown: string;
  readonly readings: readonly AskReading[];
} {
  const kept: string[] = [];
  const readings: AskReading[] = [];
  let ask: { readonly id: string; readonly fence: string } | undefined;
  let reading: { readonly fence: string; readonly lines: string[] } | undefined;
  for (const line of markdown.split("\n")) {
    if (reading !== undefined && ask !== undefined) {
      reading.lines.push(line);
      if (line === reading.fence) {
        readings.push({ ask: ask.id, markdown: `${reading.lines.join("\n")}\n` });
        reading = undefined;
      }
      continue;
    }
    const opening = /^(:{4,})ask\{#([^\s}]+)/.exec(line);
    if (opening !== null) ask = { fence: opening[1] ?? "", id: opening[2] ?? "" };
    else if (line === ask?.fence) ask = undefined;
    const inAsk = ask === undefined ? null : /^(:{3,})reading\{/.exec(line);
    if (inAsk !== null) {
      reading = { fence: inAsk[1] ?? "", lines: [line] };
      continue;
    }
    kept.push(line);
  }
  return { markdown: kept.join("\n"), readings };
}

/** Has alice answer each ask of `readings` on issue `issue`, then has the agent write its reading
 *  inside that ask of document `artifactId`. */
export async function answerAndAddReadings(
  issue: string,
  artifactId: string,
  readings: readonly AskReading[]
): Promise<void> {
  for (const { ask, markdown } of readings) {
    let row: string | undefined;
    await expect
      .poll(
        async () => {
          row = ((await getIssue(issue)).open_asks ?? []).find((open) => open.block_id === ask)?.id;
          return row;
        },
        { message: `the ask ${ask} is indexed` }
      )
      .toBeDefined();
    await answerAsk(
      row ?? "",
      { expected_edited_at: null, text: "Answered, so the agent can write its reading." },
      { login: "alice" }
    );
    await editArtifact(
      artifactId,
      { ops: [{ into: `block:${ask}`, markdown, op: "insert" }] },
      { as: "agent" }
    );
  }
}
