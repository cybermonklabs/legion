import { expect, test } from "bun:test";

import { type PastedRow, pastedRows } from "./paste-rows";
import type { LineKind } from "./tree-lines";

type Drawn = string | readonly [string, ...Drawn[]];

function wordsOf({ kind, multiple, negative, options = [], text }: PastedRow): string {
  const chosen = options.map(({ description, label }) =>
    description === undefined ? label : `${label} = ${description}`
  );
  return [
    kind === "post" ? text : `#${kind} ${text}`,
    ...(negative === undefined ? [] : [`fails when ${negative}`]),
    ...(chosen.length === 0 ? [] : [`options ${chosen.join(" / ")}`]),
    ...(multiple === true ? ["several"] : []),
  ].join(" | ");
}

const drawn = (row: PastedRow): Drawn =>
  row.children.length === 0 ? wordsOf(row) : [wordsOf(row), ...row.children.map(drawn)];

const ANY = ["post", "question", "requirement"] as const;

const ASK = ':::ask{#q-1 urgency="med" multiple="false" state="open"}';

const TABLE: readonly {
  readonly kinds?: readonly LineKind[];
  readonly pasted: string;
  readonly rows: readonly Drawn[] | undefined;
  readonly says: string;
}[] = [
  { says: "one paragraph is today's paste", pasted: "The log keeps its order.", rows: undefined },
  {
    says: "a soft line break stays in its row",
    pasted: "The log\nkeeps its order.",
    rows: undefined,
  },
  { says: "no words are today's paste", pasted: " \n\n", rows: undefined },
  {
    says: "each paragraph is a row",
    pasted: "The log\nkeeps its order.\n\nIt keeps each photo.",
    rows: ["The log\nkeeps its order.", "It keeps each photo."],
  },
  {
    says: "a heading holds what stands under it",
    pasted: "# Log\n\nIntro.\n\n## Photos\n\nEach one.\n\n## Order\n\nKept.\n\n# End\n\nDone.",
    rows: [
      ["Log", "Intro.", ["Photos", "Each one."], ["Order", "Kept."]],
      ["End", "Done."],
    ],
  },
  {
    says: "words above the first heading stand at the top, and a deeper first heading holds its own",
    pasted: "Before.\n\n### Deep\n\nUnder it.\n\n## Less deep\n\nUnder that.",
    rows: ["Before.", ["Deep", "Under it."], ["Less deep", "Under that."]],
  },
  {
    says: "a list's items stand under each other by their indent",
    pasted: "- One\n  - One a\n    still one a\n  - One b\n- Two",
    rows: [["One", "One a\nstill one a", "One b"], "Two"],
  },
  {
    says: "a list stands beside the paragraph above it",
    pasted: "The log keeps:\n\n- its order\n- its photos",
    rows: ["The log keeps:", "its order", "its photos"],
  },
  {
    says: "a numbered item keeps its number, a task its mark",
    pasted: "3. Third\n4. Fourth\n\n- [ ] Open\n- [x] Done",
    rows: ["3. Third", "4. Fourth", "[ ] Open", "[x] Done"],
  },
  {
    says: "an item's second paragraph stays in its row, and a list after it stands under it",
    pasted: "- One\n\n  More of one.\n\n  - Under one\n\n  After the list.\n- Two",
    rows: [["One\n\nMore of one.", "Under one", "After the list."], "Two"],
  },
  {
    says: "a table, a code block and a quote each stay one row as written",
    pasted:
      "| a | b |\n|---|---|\n| 1 | 2 |\n\n```sh\n# not a heading\n\n- not an item\n```\n\n> Quoted\n>\n> twice",
    rows: [
      "| a | b |\n|---|---|\n| 1 | 2 |",
      "```sh\n# not a heading\n\n- not an item\n```",
      "> Quoted\n>\n> twice",
    ],
  },
  {
    says: "a callout, a step and a decision are one row of their words, with no markup",
    pasted:
      '::::callout{#c-1 kind="note" title="Note"}\nRead it.\n\nTwice.\n::::\n\n:::plan_task{#s-1 serves="dispatch://CORE-1/spec#b-r-1" size="S"}\nWrite the log.\n:::\n\n::::decision{#d-1 uncertainty="low"}\nKeep one log.\n\n:::reading{#x-1}\nOne is enough.\n:::\n::::',
    rows: ["Note\n\nRead it.\n\nTwice.", "Write the log.", "Keep one log.\n\nOne is enough."],
  },
  { says: "a rule between two paragraphs has no words", pasted: "A\n\n---\n\nB", rows: ["A", "B"] },
  {
    says: "an open ask is a question with its options",
    pasted: `${ASK}\nWhich photo\ncomes first?\n\n- Oldest: It was taken first.\n- Newest\n:::`,
    rows: ["#question Which photo\ncomes first? | options Oldest = It was taken first. / Newest"],
  },
  {
    says: "an ask that takes several options says so, and one with no list has none",
    pasted: `${ASK.replace("false", "true")}\nWhich?\n\n- A\n- B\n:::\n\n${ASK}\nWhy?\n:::`,
    rows: ["#question Which? | options A / B | several", "#question Why?"],
  },
  {
    says: "an ask whose list is no plain list of options keeps all its words in the question",
    pasted: `${ASK}\nWhich?\n\n- A\n  - because\n- B\n:::`,
    rows: ["#question Which?\n\n- A\n  - because\n- B"],
  },
  {
    says: "an answered ask is asked of nobody again: its words are a post, its answer stands under it",
    pasted:
      ':::ask{#q-2 state="answered" answered_by="alice" selected="[&#x22;Five&#x22;]" answer="Half of them."}\nHow many?\n\n- Two\n- Five\n:::',
    rows: [["How many?\n\n- Two\n- Five", "Five\n\nHalf of them."]],
  },
  {
    says: "a requirement under a heading is that row, and a check stands under the requirement it serves",
    pasted:
      '## Needs\n\n:::requirement{#r-1}\n**R1.** The log keeps\nits order.\n:::\n\n## Checks\n\n:::check{#k-1 serves="dispatch://CORE-1/spec#b-r-1" negative_control="Write &quot;out&quot; of order."}\nRead it back.\n:::',
    rows: [
      [
        "Needs",
        [
          "#requirement **R1.** The log keeps\nits order.",
          '#check Read it back. | fails when Write "out" of order.',
        ],
      ],
      "Checks",
    ],
  },
  {
    says: "a check pasted right under a requirement is that row",
    kinds: ["post", "question", "check"],
    pasted:
      ':::check{#k-1 serves="dispatch://CORE-1/spec#b-r-9" negative_control="Skip one."}\nRead it back.\n:::',
    rows: ["#check Read it back. | fails when Skip one."],
  },
  {
    says: "a check whose requirement is not in the paste, and a requirement where none may stand, are posts of their words",
    kinds: ["post", "question"],
    pasted:
      ':::requirement{#r-1}\nThe log keeps its order.\n:::\n\n:::check{#k-1 serves="dispatch://CORE-1/spec#b-r-1" negative_control="Skip one."}\nRead it back.\n:::\n\n:::check{#k-2 serves="dispatch://CORE-1/spec#b-r-9"}\nRead all.\n:::',
    rows: ["The log keeps its order.", "Read it back.\n\nFails when Skip one.", "Read all."],
  },
  {
    says: "a check that does not say when it fails is a post of its words under its requirement",
    pasted:
      ':::requirement{#r-1}\nThe log keeps its order.\n:::\n\n:::check{#k-1 serves="dispatch://CORE-1/spec#b-r-1"}\nRead it back.\n:::',
    rows: [["#requirement The log keeps its order.", "Read it back."]],
  },
  {
    says: "a check that serves several requirements stands under the first of them, also by a pinned address",
    pasted:
      ':::requirement{#r1}\nThe log keeps its order.\n:::\n\n:::requirement{#r:2}\nIt keeps each photo.\n:::\n\n:::check{#k1 serves="dispatch://CORE-1/spec#b-r-9 dispatch://CORE-1/spec#b-r%3A2@v3" negative_control="Skip one."}\nRead it back.\n:::',
    rows: [
      "#requirement The log keeps its order.",
      ["#requirement It keeps each photo.", "#check Read it back. | fails when Skip one."],
    ],
  },
  {
    says: "an ask inside an item stands under it, one inside a quote or a callout takes its place",
    pasted: `- Pick.\n\n  ${ASK}\n  Which?\n\n  - A\n  - B\n  :::\n- Go.\n\n> Said:\n>\n> ${ASK}\n> Why?\n> :::\n\n::::callout{#c-1 title="Note"}\nRead.\n\n${ASK}\nWho?\n:::\n::::`,
    rows: [
      ["Pick.", "#question Which? | options A / B"],
      "Go.",
      "> Said:",
      "#question Why?",
      ["Note", "Read.", "#question Who?"],
    ],
  },
  {
    says: "an ask with no end, and one in a code block, are words",
    pasted: `${ASK}\nWhich?\n\n~~~\n${ASK}\nWhy?\n:::\n~~~`,
    rows: [`${ASK}\nWhich?`, `~~~\n${ASK}\nWhy?\n:::\n~~~`],
  },
  {
    says: "Windows line ends are line ends",
    pasted: "# A\r\n\r\nB\r\nC\r\n",
    rows: [["A", "B\nC"]],
  },
];

for (const { kinds = ANY, pasted, rows, says } of TABLE) {
  test(`paste: ${says}`, () => {
    expect(pastedRows(pasted, kinds)?.map(drawn) as readonly Drawn[] | undefined).toEqual(
      rows as never
    );
  });
}

const wordsOfText = (text: string): string[] => text.match(/[\p{L}\p{N}]+/gu) ?? [];

const everyWord = ({ children, negative = "", options = [], text }: PastedRow): string[] => [
  ...[text, negative, ...options.flatMap(({ description = "", label }) => [label, description])],
  ...children.flatMap(everyWord),
];

test("paste: each word of the source stands once in the rows, and what is added comes from a block's attributes", () => {
  const opener = /^[> ]*:{3,}[a-z_]+\{.*\}$/gmu;
  for (const { kinds = ANY, pasted, says } of TABLE) {
    const rows = pastedRows(pasted, kinds);
    if (rows === undefined) continue;
    const left = rows.flatMap(everyWord).flatMap(wordsOfText);
    const source = pasted.includes("~~~") ? pasted : pasted.replace(opener, "");
    for (const word of wordsOfText(source)) {
      const at = left.indexOf(word);
      expect(at, `${says}: the word "${word}" is lost`).not.toBe(-1);
      left.splice(at, 1);
    }
    const fromAttributes = new Set([
      "Fails",
      "when",
      ...wordsOfText((pasted.match(opener) ?? []).join("\n")),
    ]);
    expect(
      left.filter((word) => !fromAttributes.has(word)),
      `${says}: added words`
    ).toEqual([]);
  }
});
