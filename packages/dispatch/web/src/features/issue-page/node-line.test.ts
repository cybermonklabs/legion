import { beforeAll, expect, test } from "bun:test";
import type { DisplayTree } from "@legion/contracts";
import { render, renderHook, waitFor } from "@testing-library/react";
import { createElement } from "react";
import { SENTENCE_TABLE } from "../../__tests__/sentence-table";
import { storedReading } from "../decision-card/stored-reading";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { usePlainHeadline } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { wordsOf } from "../refs/tree-fragment";
import { drawnLine, FIRST_LINE_LIMIT, firstLineOf } from "./first-line";
import { useNodeLine } from "./node-line";
import { nodeLineOf, projectedNames, publishingNames } from "./projection-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "CORE-1";

function readingOf(words: string): DisplayTree {
  return {
    content: [{ content: [{ text: words, type: "text" }], type: "paragraph" }],
    type: "doc",
  };
}

function lineOf(text: string, tree?: DisplayTree): string {
  return nodeLineOf({ id: "d1", text, tree, type: "decision" });
}

test("a first line ends at a sentence, at a word, or at the limit where there is no word", () => {
  expect(firstLineOf("One sentence. And another.")).toEqual({
    cut: true,
    line: "One sentence.",
    sentence: true,
  });
  const long =
    "Every property of the issue that carries a value is visible at every width the page draws, " +
    "with no control opened and no sideways scroll. The right-hand panel holds the rest.";
  const first = firstLineOf(long);
  expect(first.cut).toBe(true);
  expect(first.line.length).toBeLessThanOrEqual(100);
  expect(long.startsWith(first.line)).toBe(true);
  expect(long.charAt(first.line.length)).toBe(" ");
  expect(firstLineOf("Short enough.")).toEqual({
    cut: false,
    line: "Short enough.",
    sentence: true,
  });
  expect(firstLineOf("")).toEqual({ cut: false, line: "", sentence: false });

  const unbroken = "a".repeat(FIRST_LINE_LIMIT + 20);
  expect(firstLineOf(unbroken)).toEqual({
    cut: true,
    line: "a".repeat(FIRST_LINE_LIMIT),
    sentence: false,
  });
  const atTheEdge = `${"a".repeat(FIRST_LINE_LIMIT)} tail`;
  expect(firstLineOf(atTheEdge)).toEqual({
    cut: true,
    line: "a".repeat(FIRST_LINE_LIMIT),
    sentence: false,
  });
});

test("a first line ends where every row of the sentence table ends its first sentence", () => {
  for (const row of SENTENCE_TABLE) {
    expect(row.text.length, `${row.id} is under the line's limit`).toBeLessThanOrEqual(
      FIRST_LINE_LIMIT
    );
    if (row.first === undefined) continue;
    expect(firstLineOf(row.text).line, row.id).toBe(row.first);
  }
});

test("a first line cut at the limit never ends inside a surrogate pair", () => {
  const face = "\u{1F600}";
  const line = firstLineOf(`a${face.repeat(75)}`);
  expect(line).toEqual({ cut: true, line: `a${face.repeat(49)}`, sentence: false });
  const last = line.line.charCodeAt(line.line.length - 1);
  expect(last >= 0xd800 && last <= 0xdbff).toBe(false);
  expect(decodeURIComponent(encodeURIComponent(line.line))).toBe(line.line);
  expect(firstLineOf(face.repeat(75))).toEqual({
    cut: true,
    line: face.repeat(50),
    sentence: false,
  });
});

test("a leading label is no sentence end", () => {
  expect(firstLineOf("R1. Draw the tree from one read. Then the rest.")).toEqual({
    cut: true,
    line: "R1. Draw the tree from one read.",
    sentence: true,
  });
  expect(firstLineOf("12. Twelve.")).toEqual({ cut: false, line: "12. Twelve.", sentence: true });
  expect(firstLineOf("t3. Cut the patch.").line).toBe("t3. Cut the patch.");
  expect(firstLineOf("1.2. Nested.").line).toBe("1.2. Nested.");
  expect(firstLineOf("Mr. Smith went home.").line).toBe("Mr.");
  expect(firstLineOf("R1234. Six.").line).toBe("R1234.");
  expect(firstLineOf("1.2.3. Six.").line).toBe("1.2.3.");

  const long = firstLineOf(`R1. ${"word ".repeat(30)}`);
  expect(long.line.length).toBeLessThanOrEqual(100);
  expect(long.line.startsWith("R1. ")).toBe(true);
  expect(long.cut).toBe(true);
  expect(drawnLine(long).endsWith("…")).toBe(true);
  expect(firstLineOf(`R1. ${"a".repeat(200)}`)).toEqual({
    cut: true,
    line: `R1. ${"a".repeat(96)}`,
    sentence: false,
  });
});

test("a first line draws its ellipsis only where the cut ended inside a sentence", () => {
  expect(drawnLine({ cut: true, line: "Thread 1 opens here.", sentence: true })).toBe(
    "Thread 1 opens here."
  );
  expect(drawnLine(firstLineOf("Thread 1 opens here. Thread 2 follows."))).toBe(
    "Thread 1 opens here."
  );
  const inside = firstLineOf(`${"word ".repeat(30)}and the end.`);
  expect(inside.cut).toBe(true);
  expect(drawnLine(inside)).toBe(`${inside.line}…`);
  expect(drawnLine({ cut: false, line: "No mark at its end", sentence: false })).toBe(
    "No mark at its end"
  );
  expect(drawnLine(firstLineOf(`${"x".repeat(99)}.yyyy more words here`)).endsWith("…")).toBe(true);
});

test("a first line cut after the author's own ellipsis draws no second one", () => {
  const words = `${"word ".repeat(19)}wait…`;
  const trailing = firstLineOf(`${words} and then more words follow here.`);
  expect(trailing).toEqual({ cut: true, line: words, sentence: false });
  expect(drawnLine(trailing)).toBe(words);
  expect(drawnLine({ cut: true, line: "Hold on, wait…", sentence: false })).toBe("Hold on, wait…");
  const plain = firstLineOf(`${"word ".repeat(30)}and the end.`);
  expect(plain.sentence).toBe(false);
  expect(drawnLine(plain)).toBe(`${plain.line}…`);
});

test("a node's one line is cut from its first block, so a heading is never run into its body", () => {
  const text = "## Keep it\n\nKeep the model pure.";
  const reading: DisplayTree = {
    content: [
      { attrs: { level: 2 }, content: [{ text: "Keep it", type: "text" }], type: "heading" },
      { content: [{ text: "Keep the model pure.", type: "text" }], type: "paragraph" },
    ],
    type: "doc",
  };
  const line = lineOf(text, reading);
  expect(line).toBe("Keep it");
  expect(firstLineOf(line)).toEqual({ cut: false, line: "Keep it", sentence: false });
  expect(drawnLine(firstLineOf(line))).toBe("Keep it");
  expect(lineOf(text)).toBe("Keep it");
});

test("a node's line from a stored heading leaves out its marker once", () => {
  expect(lineOf("## # 1 rule\n\nbody")).toBe("# 1 rule");
});

test("a node that opens with a list draws its first item's words, never the whole list's", () => {
  expect(lineOf("- Keep the old page\n- Then drop it")).toBe("Keep the old page");
  expect(lineOf("1. Keep the old page\n2. Then drop it")).toBe("1. Keep the old page");
});

test("an address in code stays as written in a node's line, from a reading and from stored text", async () => {
  const stored = "Run `dispatch read dispatch://CORE-2` before dispatch://CORE-3 lands.";
  const inline: DisplayTree = {
    content: [
      {
        content: [
          { text: "Run ", type: "text" },
          {
            marks: [{ type: "inlineCode" }],
            text: "dispatch read dispatch://CORE-2",
            type: "text",
          },
          { text: " before dispatch://CORE-3 lands.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  const fenced: DisplayTree = {
    content: [
      {
        attrs: { language: "sh" },
        content: [{ text: "dispatch read dispatch://CORE-2", type: "text" }],
        type: "code_block",
      },
      readingOf("Then dispatch://CORE-3."),
    ],
    type: "doc",
  };
  const sent = structuredClone([inline, fenced]);
  const written = "Run dispatch read dispatch://CORE-2 before dispatch://CORE-3 lands.";
  expect(lineOf(stored, inline)).toBe(written);
  expect(
    lineOf("```sh\ndispatch read dispatch://CORE-2\n```\n\nThen dispatch://CORE-3.", fenced)
  ).toBe("dispatch read dispatch://CORE-2");
  expect(lineOf(stored)).toBe(written);
  const projected = renderHook(
    () => usePlainHeadline(inline, undefined, { taskComments: WHOLE_TEXT }),
    {
      wrapper: publishingNames(
        new Map([
          ["dispatch://CORE-2", "Warm the cache"],
          ["dispatch://CORE-3", "Drain the queue"],
        ])
      ),
    }
  );
  try {
    await waitFor(() =>
      expect(projected.result.current.text?.text).toBe(
        "Run dispatch read dispatch://CORE-2 before CORE-3 lands."
      )
    );
  } finally {
    projected.unmount();
  }
  expect([inline, fenced]).toEqual(sent);
});

test("a node's one line is cut from its first block that holds words, past a rule or an image", () => {
  const paragraph = (words: string): DisplayTree => ({
    content: [{ text: words, type: "text" }],
    type: "paragraph",
  });
  const ruled: DisplayTree = {
    content: [{ type: "horizontal_rule" }, paragraph("Keep the model pure.")],
    type: "doc",
  };
  const pictured: DisplayTree = {
    content: [
      {
        content: [{ attrs: { alt: "diagram", src: "shot.png" }, type: "image" }],
        type: "paragraph",
      },
      paragraph("Draw it once."),
    ],
    type: "doc",
  };
  for (const tree of [ruled, undefined]) {
    expect(lineOf("---\n\nKeep the model pure.", tree)).toBe("Keep the model pure.");
  }
  for (const tree of [pictured, undefined]) {
    expect(lineOf("![diagram](shot.png)\n\nDraw it once.", tree)).toBe("Draw it once.");
  }
});

test("a plan task written `**1\\. …**` keeps its label in its line, from its reading and from its stored text", () => {
  const words =
    "**1\\. Stand the harness up and record what the page is today.** Run the steps the " +
    "Verification document names: `bun install`, and a database of your own.";
  const reading: DisplayTree = {
    content: [
      {
        content: [
          {
            marks: [{ type: "strong" }],
            text: "1. Stand the harness up and record what the page is today.",
            type: "text",
          },
          { text: " Run the steps the Verification document names: ", type: "text" },
          { marks: [{ type: "inlineCode" }], text: "bun install", type: "text" },
          { text: ", and a database of your own.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  for (const tree of [reading, undefined]) {
    expect(lineOf(words, tree)).toBe("1. Stand the harness up and record what the page is today.");
  }
});

test("the line of the issue and of a child issue is its title as written", () => {
  for (const [title, line] of [
    ["1. Migrate the table", "1. Migrate the table"],
    ["Add `x` flag", "Add `x` flag"],
    ["Fix <script> handling", "Fix <script> handling"],
    ["Follow dispatch://CORE-3 up", "Follow dispatch://CORE-3 up"],
    ["Migrate the table\n- then drop it", "Migrate the table - then drop it"],
    ["  Migrate   the\n\ntable  ", "Migrate the table"],
  ] as const) {
    expect(nodeLineOf({ id: KEY, text: title, type: "issue" }), title).toBe(`${KEY} ${line}`);
    expect(nodeLineOf({ id: "CORE-2", text: title, type: "child_issue" }), title).toBe(line);
  }
});

test("the issue's own line reads a label after its key, and names nothing in its key", () => {
  const issue = { id: KEY, text: "1. Ship it now. Then the rest of it.", type: "issue" } as const;
  expect(nodeLineOf(issue)).toBe(`${KEY} 1. Ship it now.`);
  const named = renderHook(() => useNodeLine(issue, { surface: "issue-pin" }), {
    wrapper: publishingNames(new Map([[`dispatch://${KEY}`, "Ship it now"]])),
  });
  try {
    expect(named.result.current.line).toBe(`${KEY} 1. Ship it now.`);
  } finally {
    named.unmount();
  }
});

test("a collapsed message headline localizes UTC only for the stored session author", async () => {
  const utc = "2026-03-08T06:30:00Z";
  const filename = `snapshot-${utc}.log`;
  const body = `Open ${utc} with snapshot-**${utc}**.log`;
  function Headline({ author }: { author: "session" | "user" }) {
    return useNodeLine(
      {
        id: "m1",
        source: textSourceOf("message", "m1", KEY, undefined, author),
        text: body,
        tree: undefined,
        type: "message",
      },
      { surface: "issue-pin" }
    ).rendered;
  }
  const wrapper = publishingNames(new Map());
  const session = render(createElement(Headline, { author: "session" }), { wrapper });
  const human = render(createElement(Headline, { author: "user" }), { wrapper });
  try {
    await waitFor(() => {
      expect(session.container.querySelector("time")?.dateTime).toBe(utc);
      expect(session.container.querySelectorAll("time")).toHaveLength(1);
      expect(session.container.textContent).toContain(filename);
      expect(human.container.textContent).toBe(`Open ${utc} with ${filename}`);
      expect(human.container.querySelector("time")).toBeNull();
    });
  } finally {
    session.unmount();
    human.unmount();
  }
});

test("a bare address in a node's line reads as written until it is named, from a reading and from stored text", async () => {
  for (const [words, line] of [
    ["Do it as dispatch://CORE-2 says. Then more.", "Do it as dispatch://CORE-2 says."],
    [
      "As dispatch://ACME-1196/spec#b-r1, read it first. Then more.",
      "As dispatch://ACME-1196/spec#b-r1, read it first.",
    ],
    ["It is in dispatch://CORE-2/comment/c9. Then more.", "It is in dispatch://CORE-2/comment/c9."],
    [
      "Not dispatch://CORE-2/nowhere, dispatch://core-2 or dispatch:// but dispatch://CORE-2.",
      "Not dispatch://CORE-2/nowhere, dispatch://core-2 or dispatch:// but dispatch://CORE-2.",
    ],
  ] as const) {
    expect(lineOf(words, readingOf(words))).toBe(line);
    expect(lineOf(words)).toBe(line);
  }
  const projected = renderHook(
    () =>
      usePlainHeadline(readingOf("Do it as dispatch://CORE-2 says. Then more."), undefined, {
        taskComments: WHOLE_TEXT,
      }),
    { wrapper: publishingNames(new Map([["dispatch://CORE-2", "Warm the cache"]])) }
  );
  try {
    await waitFor(() =>
      expect(projected.result.current.text?.text).toBe("Do it as CORE-2 says. Then more.")
    );
  } finally {
    projected.unmount();
  }
});

test("a stored text read to plain words holds the words of the server's reading of it", () => {
  for (const [stored, reading] of [
    ["Hold the deploy.\n\n<!-- legion-outbox:11715 -->", "Hold the deploy."],
    [
      'Fixed in abc1234.\n\n<!-- legion: {"session":"s-1","phase":"implementing"} -->',
      "Fixed in abc1234.",
    ],
    [
      "Done. <sub>Posted by the Legion implementer.</sub>",
      "Done. Posted by the Legion implementer.",
    ],
    ["See [the doc](https://example.com/a_(b)) first.", "See the doc first."],
    ["| Reading | At 1440 px |\n|---|---|\n| one | two |", "Reading At 1440 px one two"],
    ["~~gone~~ and ~also~ gone.", "gone and also gone."],
    ["* * *\n\nAfter the rule.", "After the rule."],
  ] as const) {
    const names = projectedNames(
      new Map([["stored", { taskComments: WHOLE_TEXT, tree: storedReading(stored) }]])
    );
    expect(names.get("stored"), stored).toBe(reading);
  }
  expect(
    nodeLineOf({ id: "c1", text: "Intro line:\n- item one\n- item two", type: "comment" })
  ).toBe("Intro line:");
});

test("the raw words of a reading keep each address as written", () => {
  const tree = storedReading("Do it as **dispatch://CORE-2** says, see <dispatch://CORE-3>.");
  expect(wordsOf(tree)).toBe("Do it as dispatch://CORE-2 says, see dispatch://CORE-3.");
  expect(
    projectedNames(new Map([["stored", { taskComments: WHOLE_TEXT, tree }]])).get("stored")
  ).toBe("Do it as CORE-2 says, see CORE-3.");
});
