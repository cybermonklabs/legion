import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { completedShellOutput } from "@legion/contracts/agent-stream";
import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { openerAsks, recordedAsk } from "../dispatch-commands/text-asks";
import {
  comparableLinesOf,
  fencedCode,
  matchedMarkdown,
  openingFence,
  pictureMarkdown,
  pictures,
  questionBlocks,
  readMarkdown,
  typedBlocks,
} from "../markdown";

/**
 * One row of `packages/envoy/internal/dispatch/pmdoc/testdata/ask-block-scanner.json`, the corpus
 * of the readers of a document's ask blocks: `questionBlocks` here and Go's `pmdoc.QuestionBlocks`,
 * both over the one Markdown engine, whose test reads the same file. `lines` is a document, `ids`
 * the ids of the ask blocks that open in it, `why` the rule the row holds.
 */
interface AskBlockScannerRow {
  readonly name: string;
  readonly why: string;
  readonly lines: readonly string[];
  readonly ids: readonly string[];
}

const SCANNER_CORPUS: readonly AskBlockScannerRow[] = JSON.parse(
  readFileSync(
    new URL(
      "../../../envoy/internal/dispatch/pmdoc/testdata/ask-block-scanner.json",
      import.meta.url
    ),
    "utf8"
  )
);

/** A line that opens the ask block `id`, with the attributes the release before wrote on it. */
const opener = (id: string) => `:::ask{#${id} state="answered" answer="Ship it."}`;

describe("questionBlocks", () => {
  test("the shared corpus of the ask block readers is not empty", () => {
    expect(SCANNER_CORPUS.length).toBeGreaterThan(0);
  });

  test.each([...SCANNER_CORPUS])("$name", ({ lines, ids, why }) => {
    const blocks = questionBlocks(lines.join("\n"));
    expect(
      blocks.flatMap((block) => block.id ?? []),
      why
    ).toEqual([...ids]);
  });

  test("reads lines that end in a carriage return and a line feed", () => {
    const lines = ["```", opener("a"), "```", "", opener("b"), "Ship?", ":::", ""];
    expect(questionBlocks(lines.join("\r\n")).map((block) => block.id)).toEqual(["b"]);
  });

  // The engine reads each line once, so a line of many tabs costs no more than its length.
  test("reads lines of 50,000 tabs in under one second", () => {
    const tabs = "\t".repeat(50_000);
    const lines = ["Some text.", `${tabs}|`, `|-${tabs}x|`, tabs, opener("a"), `:${tabs}x`, ":::"];
    const start = performance.now();
    const blocks = questionBlocks(lines.join("\n"));
    expect(performance.now() - start).toBeLessThan(1000);
    expect(blocks.map((block) => block.id)).toEqual(["a"]);
  });

  test("reads a block's text past the quote around it and its list item's column", () => {
    const quoted = ["> :::ask{#q}", "> Which?", ">", "> - One.", "> - Two.", "> :::"].join("\n");
    expect(questionBlocks(quoted)[0]?.text).toBe("Which?\n\n- One.\n- Two.");
    expect(questionBlocks("1. :::ask{#q}\n   Which?\n   More.\n   :::")[0]?.text).toBe(
      "Which?\nMore."
    );
  });
});

// The ask an opening line of the release before carries, read off the engine's reading of the
// line's attributes, each value with its character references read back.
describe("recordedAsk", () => {
  const ask = (line: string) => recordedAsk(questionBlocks(`${line}\nQ\n:::`)[0] ?? never());

  test("recordedAsk reads every quoted attribute of an opener, whatever its id's spelling", () => {
    expect(
      ask(
        ':::ask{#q state="answered" answered_by="bob" answered_at="2026-11-18T12:05:00Z" selected="[&#x22;REST&#x22;]" answer="Plain &#x22;HTTP&#x22;.&#xA;Next." copied_from="c-1" copied_from_document="CORE-1/spec"}'
      )
    ).toEqual({
      block_id: "q",
      state: "answered",
      answered_by: "bob",
      answered_at: "2026-11-18T12:05:00Z",
      selected: ["REST"],
      answer: 'Plain "HTTP".\nNext.',
      copied_from: "c-1",
      copied_from_document: "CORE-1/spec",
    });
    expect(ask(':::ask{id="a&#xA;b" state="open"}')).toEqual({ block_id: "a\nb", state: "open" });
  });

  test("recordedAsk reads a name written twice as its last value, and no ask off a block with no id", () => {
    expect(ask(':::ask{#a state="open" state="answered"}')?.state).toBe("answered");
    expect(ask(':::ask{state="open"}')).toBeUndefined();
    expect(ask(':::ask{#a __proto__="x" constructor="y"}')).toEqual({ block_id: "a" });
  });

  test("recordedAsk reads a state only where it is open, answered or resolved", () => {
    for (const state of ["open", "answered", "resolved"] as const) {
      expect(ask(`:::ask{#a state="${state}"}`)).toEqual({ block_id: "a", state });
    }
    expect(ask(':::ask{#a state="bogus"}')).toEqual({ block_id: "a" });
  });

  test("openerAsks reads no opener quoted in fenced code or front matter", () => {
    const markdown = ["---", opener("front"), "---", "", "```", opener("code"), "```"].join("\n");
    expect(openerAsks(questionBlocks(markdown))).toEqual([]);
  });
});

function never(): never {
  throw new Error("the row reads no block");
}

describe("pictures", () => {
  const address = "dispatch://LEGION-1/artifact/shot-png@v1";

  test("reads the pictures a text shows, in order", () => {
    const text = `Here ![shot.png](${address}) and ![a\\]b.png](${address} "the shot").`;
    expect(pictures(text).map((picture) => picture.address)).toEqual([address, address]);
  });

  test("reads the pinned picture beside a pending picture but not the pending picture", () => {
    const text = `![a.png](pending-upload:01234567-89ab-4cde-8fab-0123456789ab) ![shot.png](${address})`;
    expect(pictures(text).map((picture) => picture.address)).toEqual([address]);
  });

  test("reads no picture written in code, and none a reference definition gives", () => {
    const text = `\`![a](${address})\`\n\n    ![b](${address})\n\n![c][r]\n\n[r]: ${address}`;
    expect(pictures(text)).toEqual([]);
  });

  test("reads no caption across a blank line", () => {
    const text = `![shot\n\n.png](${address})\n\n![two.png](${address})`;
    expect(pictures(text).map((picture) => picture.address)).toEqual([address]);
  });

  test("a picture the engine writes reads back as its address", () => {
    for (const name of ["shot.png", "a_b [v2] `final`\\draft.png", "<x>&amp;.png"]) {
      const line = pictureMarkdown(name, address);
      expect(pictures(line).map((picture) => picture.address)).toEqual([address]);
    }
    expect(pictureMarkdown("a_b.png", address)).toBe(`![a\\_b.png](${address})`);
  });
});

describe("comparableLinesOf", () => {
  const address = "dispatch://agent/s1/artifact/i3-blue96-png@v1";

  test("takes out the pictures, trims each line and drops the empty ones", () => {
    expect(comparableLinesOf(`  Look at this ![blue](${address})  \n\n  and this  \n`)).toEqual([
      "Look at this",
      "and this",
    ]);
  });

  test("leaves text that only looks like a picture, which is no picture at all", () => {
    expect(comparableLinesOf("![shot.png](https://example.test/shot.png)")).toEqual([
      "![shot.png](https://example.test/shot.png)",
    ]);
  });
});

describe("fencedCode and openingFence", () => {
  test("writes a fence longer than any run of backticks inside", () => {
    expect(fencedCode("hi")).toBe("```\nhi\n```");
    expect(fencedCode("a ``` b\n````\nc")).toBe("`````\na ``` b\n````\nc\n`````");
  });

  test("writes a language on the engine's fence without changing its code", () => {
    const text = '{"target":"```"}';
    const markdown = fencedCode(text, "json");
    expect(markdown).toBe('````json\n{"target":"```"}\n````');
    const block = readMarkdown(markdown).root.children?.[0];
    expect(block?.type).toBe("code");
    expect(block?.lang).toBe("json");
    expect(block?.value).toBe(text);
  });

  test("reads the fenced block a report's output opens with, as the completed-report reader takes it", () => {
    const body = "!ls";
    const report = `${body}\n\n${fencedCode("one.txt")}\n\nThe command ended with exit status 1.`;
    const fence = openingFence(report, body.length + 2);
    expect(fence).toEqual({ start: 5, end: 5 + fencedCode("one.txt").length });
    expect(completedShellOutput(report, body, fence)).toBe(report.slice(5));
  });

  test("reads no fence where the text opens with none, or with one it does not close", () => {
    expect(openingFence("The command printed nothing.")).toBeUndefined();
    expect(openingFence("```\nhi")).toBeUndefined();
    expect(openingFence("```sh\nhi\n```")).toBeUndefined();
  });
});

describe("matchedMarkdown", () => {
  test("writes each matched run strong", () => {
    expect(matchedMarkdown(snippetSegments("the <mark>astrolabe</mark> here"))).toBe(
      "the **astrolabe** here"
    );
  });

  test("writes the stored text's own formatting as the engine writes it, never escaped twice", () => {
    expect(matchedMarkdown(snippetSegments("see *it* and <mark>bar</mark>"))).toBe(
      "see *it* and **bar**"
    );
  });
});

describe("typedBlocks", () => {
  test("reads each typed block's attributes, and none in code", () => {
    const markdown = [
      ':::check{#c1 when="after_merge" ci_check=" e2e "}',
      "Holds.",
      ":::",
      "",
      "```",
      ":::check{#c2}",
      "```",
    ].join("\n");
    expect(typedBlocks(markdown)).toEqual([
      { type: "check", attributes: { id: "c1", when: "after_merge", ci_check: " e2e " } },
    ]);
  });
});
