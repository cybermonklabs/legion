/** The corpus of widened typed blocks the browser rows seed and read: a requirement, a check, a
 *  plan task and a reading whose children keep `block+` and break their type's `paragraph+`, one
 *  file per type and shape, in pmdoc's `testdata/corpus-display` as `typed-kinds.ts` reads it. A
 *  spec reads a file inside its row, never at module level: the harness's default listing loads
 *  every spec module, and its Bazel data holds no file of pmdoc's corpus. The web suites'
 *  `web/src/__tests__/content-shapes.ts` cannot be imported here, since it imports the web build's
 *  JSON schema, which Playwright's loader takes only with an import attribute. */
import { readFileSync } from "node:fs";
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
  let ask: string | undefined;
  let reading: string[] | undefined;
  for (const line of markdown.split("\n")) {
    const opening = /^::::ask\{#([^\s}]+)/.exec(line);
    if (opening !== null) ask = opening[1];
    else if (line === "::::") ask = undefined;
    if (ask !== undefined && reading === undefined && line.startsWith(":::reading{")) {
      reading = [line];
      continue;
    }
    if (reading !== undefined && ask !== undefined) {
      reading.push(line);
      if (line === ":::") {
        readings.push({ ask, markdown: `${reading.join("\n")}\n` });
        reading = undefined;
      }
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
