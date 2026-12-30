import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { DocumentJSON } from "../src/document-json.js";
import {
  BLOCK_ID_ATTR,
  createHeadlessProof,
  type HeadlessProofEditor,
} from "../src/lib-headless.js";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";

interface Fixture {
  readonly contexts: Readonly<Record<string, string>>;
  readonly rows: readonly {
    readonly context: string;
    readonly text: string;
    readonly browser: string;
    readonly go: string;
  }[];
  readonly readings: readonly {
    readonly markdown: string;
    readonly refused: boolean;
  }[];
}

const fixture: Fixture = JSON.parse(
  readFileSync(
    new URL(
      "../../envoy/internal/dispatch/pmdoc/testdata/directive-like-text.json",
      import.meta.url
    ),
    "utf8"
  )
);

const PLACE = "PLACE";

function placed(json: DocumentJSON, text: string): { json: DocumentJSON; count: number } {
  if (json.type === "text" && json.text?.includes(PLACE)) {
    return { json: { ...json, text: json.text.replace(PLACE, text) }, count: 1 };
  }
  let count = 0;
  const content = json.content?.map((child) => {
    const inner = placed(child, text);
    count += inner.count;
    return inner.json;
  });
  return { json: content === undefined ? json : { ...json, content }, count };
}

function withoutBlockIds(json: DocumentJSON): DocumentJSON {
  const { [BLOCK_ID_ATTR]: _, ...attrs } = json.attrs ?? {};
  return {
    ...json,
    ...(json.attrs === undefined ? {} : { attrs }),
    ...(json.content === undefined ? {} : { content: json.content.map(withoutBlockIds) }),
  };
}

function rowDocuments(engine: HeadlessProofEditor): ProseMirrorNode[] {
  return fixture.rows.map(({ context, text }) => {
    const markdown = fixture.contexts[context];
    if (markdown === undefined) throw new Error(`no context ${JSON.stringify(context)}`);
    const { json, count } = placed(engine.parseMarkdown(markdown).toJSON() as DocumentJSON, text);
    if (count !== 1) {
      throw new Error(`context ${JSON.stringify(markdown)} holds ${count} texts holding ${PLACE}`);
    }
    return engine.schema.nodeFromJSON(json);
  });
}

function label({ context, text }: Fixture["rows"][number]): string {
  return `${context} / ${JSON.stringify(text)}`;
}

test("the headless writer writes each row's browser bytes", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const documents = rowDocuments(engine);
  const wrong = fixture.rows.flatMap((row, index) => {
    const written = engine.serializeMarkdown(documents[index]);
    return written === row.browser
      ? []
      : [`${label(row)}: wrote ${JSON.stringify(written)}, want ${JSON.stringify(row.browser)}`];
  });
  expect(wrong).toEqual([]);
});

test("the live editor writes each row's browser bytes", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const documents = rowDocuments(engine);
  const wrong: string[] = [];
  await withMarksEditor(
    "",
    ({ handle }) => {
      fixture.rows.forEach((row, index) => {
        handle.setDocumentJSON(documents[index].toJSON() as DocumentJSON);
        const written = handle.getMarkdown();
        if (written !== row.browser) {
          wrong.push(
            `${label(row)}: wrote ${JSON.stringify(written)}, want ${JSON.stringify(row.browser)}`
          );
        }
      });
    },
    { blockSchema: serverBlockSchema }
  );
  expect(wrong).toEqual([]);
});

test("the strict reader reads each writer's bytes back as the document written", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const documents = rowDocuments(engine);
  const wrong = fixture.rows.flatMap((row, index) => {
    const want = withoutBlockIds(documents[index].toJSON() as DocumentJSON);
    return [
      ["browser", row.browser],
      ["Go", row.go],
    ].flatMap(([writer, markdown]) => {
      let read: DocumentJSON;
      try {
        read = withoutBlockIds(engine.parseMarkdown(markdown).toJSON() as DocumentJSON);
      } catch (error) {
        return [`${label(row)}: the ${writer} writer's ${JSON.stringify(markdown)}: ${error}`];
      }
      return Bun.deepEquals(read, want)
        ? []
        : [`${label(row)}: the ${writer} writer's ${JSON.stringify(markdown)} reads otherwise`];
    });
  });
  expect(wrong).toEqual([]);
});

test("the strict reader agrees with Go on each directive-like reading", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const wrong = fixture.readings.flatMap(({ markdown, refused }, index) => {
    let taken = true;
    try {
      engine.parseMarkdown(markdown);
    } catch {
      taken = false;
    }
    return taken === !refused
      ? []
      : [
          `reading ${index + 1}, ${JSON.stringify(markdown)}: ${taken ? "taken" : "refused"}, want refused ${refused}`,
        ];
  });
  expect(wrong).toEqual([]);
});

test("the strict reader reports the refused line from its source offset", async () => {
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  for (const [markdown, line] of [
    ["- [ ]\n  :0{x}\n", 2],
    ["a\n\n- [ ]\n  :0{x}\n", 4],
    ["> - [ ]\n>   :0{x}\n", 2],
    ["a\n:0{x}\n", 2],
    ["a\r:0{x}\r", 2],
    ["> - [ ]  \n>   :0{x}\n", 2],
    ["> - [ ]\r\n>   :0{x}\r\n", 2],
    ["before\r\n\r\n> - [ ] \r\n>   :0{x}\r\n", 4],
    ["> - [ ]\r>   :0{x}\r", 2],
    ["- [ ]\r  :0{x}\r", 2],
  ] as const) {
    expect(() => engine.parseMarkdown(markdown)).toThrow(`line ${line}: text directives`);
  }
});
