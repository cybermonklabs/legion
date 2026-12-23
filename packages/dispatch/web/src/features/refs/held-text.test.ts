import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { graphNode } from "../../__tests__/graph-fixture";
import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import type { Actor } from "../../api/types";
import { heldWords } from "./held-text";
import { cachedReferenceNames } from "./held-text-references";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { resetMermaidDiagrams } from "./mermaid-diagrams";
import type { MermaidReply, MermaidRequest } from "./mermaid-render.worker";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The elements of a formatted body that stand on lines or in boxes of their own: each one bounds
 *  a word, as a line break does, while an inline element (a footnote's number, a link) joins the
 *  words around it. */
const BLOCKS: Record<string, true> = {
  BLOCKQUOTE: true,
  BR: true,
  DD: true,
  DETAILS: true,
  DIV: true,
  DL: true,
  DT: true,
  FIGURE: true,
  H1: true,
  H2: true,
  H3: true,
  H4: true,
  H5: true,
  H6: true,
  HEADER: true,
  HR: true,
  LI: true,
  OL: true,
  P: true,
  PRE: true,
  SECTION: true,
  SUMMARY: true,
  TABLE: true,
  TD: true,
  TH: true,
  TR: true,
  UL: true,
};

function drawnText(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
  if (!(node instanceof Element)) return "";
  let text = "";
  for (const child of node.childNodes) text += drawnText(child);
  return BLOCKS[node.tagName] ? ` ${text} ` : text;
}

function wordsOf(text: string): string[] {
  return text.split(/\s+/u).filter((word) => word !== "");
}

/** The words the full form shows for `markdown`: Dispatch's renderer with a turn's text props
 *  (`MarkdownText`), formatted, once it has drawn `figures` Mermaid figures. Without `cache` its
 *  references are unread (`resolveReferences: false`), so a reference reads as its written words,
 *  as it does in the held text with no lookup; with `cache` they resolve against what it holds,
 *  as a settled turn's do. */
async function fullWords(
  markdown: string,
  { cache, figures = 0 }: { cache?: QueryClient; figures?: number } = {}
): Promise<string[]> {
  const view = renderWithQueries(
    createElement(MarkdownBody, {
      markdown,
      preservePaintedNodes: true,
      resolveReferences: cache !== undefined,
      softBreaks: "line",
      taskComments: WHOLE_TEXT,
      wholeText: true,
    }),
    cache === undefined
      ? undefined
      : {
          wrapper: ({ children }: { children: ReactNode }) =>
            createElement(
              QueryClientProvider,
              { client: cache },
              createElement(MemoryRouter, null, children)
            ),
        }
  );
  try {
    const body = view.container.firstElementChild as HTMLElement;
    await waitFor(() => {
      expect(body.hasAttribute("data-markdown-pending")).toBe(false);
      expect(body.querySelectorAll("figure.dispatch-mermaid")).toHaveLength(figures);
    });
    expect(body.hasAttribute("data-markdown-source")).toBe(false);
    return wordsOf(drawnText(body));
  } finally {
    view.unmount();
  }
}

/** Each text a held turn may hold, by what it shows: its held words must be the words its full
 *  form shows, in the same order, so the browser's find reaches each one and none appears or
 *  leaves at the swap. */
const CASES: readonly (readonly [string, string])[] = [
  // Comments.
  [
    "an unclosed `<!--` mid-line is text and keeps every later line",
    "Note: <!-- unfinished\nmore words here\n\nA later paragraph.",
  ],
  [
    "a `<!--` in a code span is code and keeps every later line",
    "Write `<!--` to open a comment.\nThe next line.\n\nA later paragraph.",
  ],
  [
    "a `<!--` in indented code is code and keeps every later line",
    "Code:\n\n    <!-- not closed\n\nA later paragraph.",
  ],
  [
    "a comment over several lines of a paragraph draws none of its words",
    "Before <!-- legion:\nsession: hidden\n--> after\nnext",
  ],
  [
    "a comment on one line draws none of its words",
    "**Retro** complete <!-- legion: done --> today.",
  ],
  [
    "a block comment never closed hides the rest of the body, as the full form does",
    "Shown.\n\n<!-- open\nhidden\n\nalso hidden",
  ],
  [
    "a comment left open in a block of HTML hides the rest of that block only",
    "<div> <!-- x\nline two\n\nafter",
  ],
  // Underscores and stars.
  ["`__` inside a word stays", "foo__bar__baz and name__icontains"],
  ["`__` inside words of constants stays", "Set APP__DB__HOST and snake__case__name."],
  ["`__` inside a bare address stays", "See https://example.com/pkg/__init__.py now"],
  ["a glob's stars stay, as the rule of three leaves them", "Search **/*.ts files"],
  ["`_em_` loses its marks", "_word_ here and _foo_bar_ and snake_case_name"],
  [
    "emphasis inside a word and around it loses its marks",
    "*foo*bar and ***both*** and *a*b* and 2*3*4",
  ],
  ["an emphasis mark that opens nothing stays", "**unclosed and *em and a * b * c"],
  ["`~~x~~` and `~x~` lose their marks", "~~gone~~ text and ~one~ more"],
  ["an escaped backslash before emphasis leaves the backslash and loses the marks", "\\\\*emph*"],
  ["escaped marks show the marks", "\\*star\\* and \\# not heading and \\- not item\n\\> no quote"],
  [
    "an emphasis run beside an escaped mark opens and closes as the renderer's parser reads it",
    "\\**b* and a \\**b** c and *\\**b**",
  ],
  ["the rule of three weighs what is left of each run", "**a b***c d**"],
  [
    "`__` after a bare address's domain closes, and an address after an open bracket is none",
    "__init www.example.com__ and [x https://e.x/*a* y",
  ],
  [
    "a bare address leaves its trailing marks and references outside it",
    "**see https://e.x/a_b** and https://e.x/q&amp; next",
  ],
  // Code.
  ["a fence inside a quote keeps its code as written", "> ```\n> **kw**\n> ```"],
  [
    "a fence in a nested list keeps its code as written",
    "- Setup:\n  - Run:\n    ```py\n    def f(**kw): return __name__\n    ```\nDone.",
  ],
  ["indented code keeps its marks", "Code:\n\n    indented **code** and __name__\n    more"],
  ["indented code in a list item keeps its marks", "- a\n\n  para two **b**\n\n      code **c**"],
  [
    "a line of three backticks with backticks after it is no fence",
    "```npm test``` first\nthen **bold** and `code`",
  ],
  [
    "a fence closes only on a line of its own mark and nothing else",
    "```\n```js\nconst a = b**2**c;\n```\n```",
  ],
  [
    "a tilde fence with an info string draws only its code",
    "~~~x~~~ and ~one~\ninside **x**\n~~~\nafter **y**",
  ],
  [
    "a fenced block keeps its lines and loses its fences and its language",
    "```ts\n# not a heading\n- not an item **as written**\n```\n`kept` [here](x)",
  ],
  ["inline code with backticks inside keeps them", "Run ``a ` tick`` and `` `tick` `` and ` `` `"],
  [
    "marks inside a code span are the code's own characters",
    "`**a**` and `[b](c)` and `\\*` and `&amp;`",
  ],
  // Links, pictures, footnotes, references.
  ["a link with `]` in its words draws its words", "[a [b] c](u) and [`a]`](u)"],
  ["a link whose address is in angle brackets draws its words", '[x](<a b>) and [y](u "t (x)")'],
  [
    "a link whose address holds `()` draws its words",
    "[Foo](https://en.wikipedia.org/wiki/Foo_(bar)) end",
  ],
  [
    "a reference link draws its words and its definition draws none",
    'See [the docs][1].\n\n[1]: https://example.com/docs "Docs"',
  ],
  [
    "reference links of each kind draw their words, matched without case",
    "[Text][REF] and [ref][] and [ref]\n\n[ref]: /x",
  ],
  [
    "a definition over three lines draws none of its words",
    "[link](u) [](u) [ref]\n\n[ref]:\n  /dest\n  'title'",
  ],
  ["a bracket that names no definition stays", "see [x] and [y][z] here"],
  [
    "a defined label is no link before a `[` that opens no label, and is one before a `(` that opens no address",
    "[r][ and [r](not a link\n\n[r]: /u",
  ],
  [
    "a footnote draws its label where it is called and beside its note",
    "note[^1] and more[^n]\n\n[^1]: the note\n[^n]: second\n    continued",
  ],
  ["a footnote with no note is text", "see [^x] here"],
  ["a picture draws none of its words", "![a chart](c.png)"],
  [
    "pictures among words draw none of theirs",
    "Before ![alt text](pic.png) and ![](x.png) after, [![alt](i.png)](u) end",
  ],
  [
    "autolinks draw their addresses",
    "<https://example.com> and <a@b.c> and <mailto:x@y.z> and www.example.com and http://a.b/c_d_e",
  ],
  // Entities and breaks.
  [
    "`&amp;` and other references draw their characters",
    "AT&amp;T and 3 &lt; 4 &copy; 2026 &#x41; &#35; &#0; R&D",
  ],
  ["a reference no one knows stays", "a &bogus; b"],
  [
    "every named reference draws its character",
    "&alpha; &check; &hearts; &Auml; &rarr; &frac12; &NotEqualTilde;",
  ],
  ["a no-break space is no word", "a&nbsp;b"],
  ["a backslash hard break draws a break and no backslash", "First line\\\nSecond"],
  ["a trailing backslash at a paragraph's end stays", "end\\"],
  ["hard breaks with two spaces draw breaks", "line one  \nline two   \nline three"],
  ["a table under a paragraph's line loses its pipes", "Results:\n| a | b |\n|---|---|\n| c | d |"],
  // Blocks.
  [
    "a heading, a quote and a list item lose their marks",
    "## Why notes/ is skipped ##\n> a quote\n> > nested\n- one\n  * two\n+ three\n- [ ] to do\n- [x] done",
  ],
  ["an ordered list's numbers are drawn by the list, not as words", "1. one\n1. two\n10. ten"],
  ["an ordered list with `)` loses its numbers", "1) one\n2) two\n11) eleven"],
  [
    "an item numbered from other than 1 right after indented code is text, and one numbered 1 a list",
    "    code\n\n5. five\n\n    code\n  5) five\n\n    code\n\n1. one",
  ],
  ["setext headings lose their underlines", "Title\n=====\n\nSub\n---\n\na\nb\n==="],
  ["a lone `===` with no paragraph above it is text", "===\ntext"],
  ["rules draw no words", "a\n\n***\n- - -\n* * *\n___\n\nb"],
  [
    "an ATX heading loses its closing marks, and a `#` with no space is text",
    "# Head #\n#hashtag\n#\n## trailing ##   ",
  ],
  ["nested quotes lose their marks, a lazy line too", "> a\n> > b\n> c\nlazy"],
  ["a list in a quote keeps its fenced code", "> - item\n>   ```\n>   **code**\n>   ```"],
  ["a line under a list item that does not belong to it is a rule", "Title\n====\n\n- item\n---"],
  ["task items lose their boxes", "- [ ] task **b**\n- [x]  done\n-  [ ] spaced"],
  ["a table loses its pipes and its delimiter row", "| a | b |\n|---|:-:|\n| **x** | 2 |"],
  ["a table with no outer pipes loses them, its longer rows kept", "a | b\n--|--\nc | d | e\nf"],
  [
    "a row whose cells do not match the delimiter row is no table",
    "| a \\| b | `c|d` |\n|---|---|\n| x | y |",
  ],
  [
    "a reasoning part's strong words, code and table lose their marks",
    "Weighing **both** paths: **Quicksort** sorts `xs` in place.\n\n| Pass | Cost |\n|---|---|\n| `split` | n log n |",
  ],
  ["a block of HTML draws as its characters", "<div>\nhello <b>x</b>\n</div>\n\nafter **it**"],
  [
    "a block of details draws as its characters and the Markdown in it formats",
    "<details>\n<summary>Logs</summary>\n\n**inner**\n\n</details>",
  ],
  [
    "a pre or script block keeps its marks up to its closing tag",
    "<pre>\n**x**\n</pre>\n*y*\n\n<script>\n*x*\n</script>\n*z*",
  ],
  [
    "inline HTML draws as its characters, and the marks inside a tag stay",
    'plain <b>bold</b> and <a href="*x*">l</a> <br> here',
  ],
  [
    "an inline processing instruction, declaration and CDATA section draw as their characters, the marks inside them kept",
    "a <?x *a* ?> b <!X *b*> c <![CDATA[ *c* ]]> d <?y\n**e** ?> f",
  ],
  ["front matter draws its lines as written", "---\ntitle: x\n- a\n---\n\nBody"],
  ["a `---` never closed is a rule, not front matter", "---\ntitle: x\n\nbody"],
  ["an unknown typed block draws its lines as written", ':::test_case{title="Fast"}\nbody\n:::'],
  ["a check block drops its fence lines and draws its header", ":::check\nverified **now**\n:::"],
  ["a callout block drops its fence lines and draws its header", ":::callout{}\ncalled _out_\n:::"],
  ["a decision block drops its fence lines and draws its header", ":::decision\ndecided\n:::"],
  [
    "a typed block's header draws the attributes its opener writes, in the schema's order",
    ':::check{when="after_merge" surface=cli #c-1}\nran\n:::\n\n:::callout{kind="warning" title="Heads up"}\nsee\n:::',
  ],
  [
    "a typed block's `block[]` attribute draws its name and the short form of each block it points at",
    ':::check{serves="dispatch://CORE-1/spec#b-r1 dispatch://DEMO/artifact/handbook#b-x"}\nran\n:::\n\n:::decision{shaped="dispatch://CORE-1/spec#b-q1"}\nDecided.\n:::',
  ],
  [
    "a plan role draws its id as its name, beside its type",
    ':::plan_role{#reviewer type="agent"}\nReviews each change.\n:::',
  ],
  [
    "a typed block whose opener the schema refuses draws its fence lines as written",
    ':::check{when="bogus"}\nran\n:::\n\n:::decision{shaped="#q1"}\nDecided.\n:::\n\n:::callout{.wide}\nsee\n:::\n\n:::check{colour="red"}\nran\n:::\n\n:::ask{state="bogus"}\nWhich?\n:::',
  ],
  [
    "a typed block's attribute draws the characters its character references name",
    ':::callout{title="Ship &amp; tell"}\nsee\n:::',
  ],
  [
    "a typed block whose content breaks its rule draws its fence lines, and the block holding it stays typed",
    "::::callout\n:::check\n# Ran\n:::\n::::",
  ],
  [
    "a decision whose content breaks its rule draws the reading it holds as its lines",
    "::::decision{#d-1}\nThe **decision**.\n\n:::reading{#r-1}\nThe reading.\n:::\n\nAfter.\n::::",
  ],
  [
    "a reading in a block whose type it does not name draws as its lines, that block kept typed",
    "::::check\nRan **now**.\n\n:::reading{#r-1}\nThe reading.\n:::\n::::\n\nTail.",
  ],
  [
    "a reading in a callout inside a decision draws as its lines, the callout and the decision kept typed",
    ":::::decision{#d-1}\nThe decision.\n\n::::callout\n:::reading{#r-1}\nThe **reading**.\n:::\n::::\n:::::",
  ],
  [
    "a reading at the text's top draws as its lines",
    ":::reading{#r-1}\nThe **reading**.\n:::\n\nTail.",
  ],
  [
    "a decision whose content breaks its rule in a quote draws the reading it holds as its lines, the quote and its words kept",
    "Lead.\n\n> ::::decision{#d-1}\n> The **decision**.\n>\n> :::reading{#r-1}\n> The reading.\n> :::\n>\n> After.\n> ::::\n\nTail.",
  ],
  [
    "a reading a quote's end leaves open draws as its lines",
    "Lead.\n\n> :::reading{#r-1}\n> The **reading**.\n\nTail.",
  ],
  [
    "a typed block whose content breaks its rule, left open by a list item's end, draws its opening line",
    "- :::check\n  # Ran **now**\n\nTail.",
  ],
  [
    "a reading in a list item draws as its lines, the list item and its words kept",
    "Lead.\n\n- :::reading{#r-1}\n  The **reading**.\n  :::\n\nTail.",
  ],
  ["CRLF line ends are line ends", "a\r\n**b**\r\n\r\n- c\r\n```\r\n**d**\r\n```"],
  ["tabs indent code and part words", "\tcode **tab**\n\npara\twith **tab**\n-\titem"],
  [
    "a definition whose address leaves a parenthesis open, or closes one it never opened, is text",
    "[r]: /u(a\n\n[s]: /v)b\n\nSee [r] and [s].",
  ],
  [
    "a task box whose item's words go on to the next line is a box",
    "- [ ] \n  call the owner\n- [x]\nshipped",
  ],
  ["a task box over a heading's underline is the heading's words", "- [x] shipped\n  ---"],
  ["a task box on the line after its item's empty marker is a box", "-\n  [x] shipped"],
  [
    "an item that opens empty ends at a blank line, so the indented line after it is code",
    "-\n\n    # not a heading\n- next",
  ],
  [
    "code opened on a line its item did not reach lets any item open after it, but not code of its own",
    "1.   a\n\n    code\n2. b\n\nx\n\n1.\n\n    code\n    more\n2. c",
  ],
  [
    "a line that ends a paragraph or code opens no empty item inside the container it opens",
    "    code\n1. +\n\npara\n> -",
  ],
  [
    "a body that opens with a `---` no line closes opens no list, quote, note or typed block",
    "---\n\n- item\n> quoted\n:::check\nran\n:::\n\nText[^1].\n\n[^1]: note",
  ],
  ["a NUL character draws as the replacement character", "a\u0000b `c\u0000d`"],
  [
    "a comment across lines of a block of HTML joins the words on either side of it",
    "<div>before<!--\nhidden\n-->after</div>",
  ],
  [
    "an ask block draws its words and none of its fence",
    ':::ask{#ask-1 urgency="high"}\nWhich transport?\n\n* REST\n* gRPC\n:::',
  ],
  [
    "a typed block inside the parent its type names draws its header",
    "::::decision{#d-1}\nThe decision.\n\n:::reading{#r-1}\nThe reading.\n:::\n::::\n\nafter",
  ],
  [
    "an unknown directive holds blocks as a container does, its fence lines as written",
    "para\n:::note[\\`x]\n    code **x**\n:::",
  ],
];

for (const [name, markdown] of CASES) {
  test(`held text shows the words of the full form: ${name}`, async () => {
    expect(wordsOf(heldWords(markdown))).toEqual(await fullWords(markdown));
  });
}

/** Typed blocks whose content breaks their type's content rule, which the full form draws as
 *  text, and the held text they draw: their fence lines as written around their words. */
const REFUSED_CONTENT: readonly (readonly [string, string, string])[] = [
  ["a heading in a block of paragraphs", ":::check\n# Ran\n:::", ":::check\nRan\n:::"],
  ["a list in a block of paragraphs", ":::check\n- ran\n:::", ":::check\nran\n:::"],
  [
    "a fence in a block of paragraphs",
    ":::requirement\n```\nmake test\n```\n:::",
    ":::requirement\nmake test\n:::",
  ],
  ["a quote in a block of paragraphs", ":::plan_task\n> quoted\n:::", ":::plan_task\nquoted\n:::"],
  [
    "a table in a block of paragraphs",
    ":::check\n| a | b |\n|---|---|\n| c | d |\n:::",
    ":::check\na b\nc d\n:::",
  ],
  ["a rule in a block of paragraphs", ":::check\nran\n\n---\n:::", ":::check\nran\n\n\n:::"],
  [
    "a paragraph after an ask's list",
    ":::ask\nWhich?\n\n- A\n- B\n\nMore.\n:::",
    ":::ask\nWhich?\n\nA\nB\n\nMore.\n:::",
  ],
  [
    "a second list in an ask, opened by another marker",
    ":::ask\nWhich?\n\n- A\n* B\n:::",
    ":::ask\nWhich?\n\nA\nB\n:::",
  ],
  ["a heading in a block the text leaves open", ":::check\n# Ran", ":::check\nRan"],
];

for (const [name, markdown, held] of REFUSED_CONTENT) {
  test(`a typed block whose content breaks its rule draws its fence lines as written: ${name}`, () => {
    expect(heldWords(markdown)).toBe(held);
  });
}

/** A drawing the diagram renderer could make of any source. */
const DRAWN_SVG =
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10"/></svg>';

/** Stands in for the diagram renderer's worker, which happy-dom has none of: ready once made, it
 *  answers each source with one drawing, so the full form draws each figure it would in a
 *  browser. Like a worker's messages, each arrives after the call that caused it returns. */
class DrawingWorker {
  private readonly listeners: ((event: { data: MermaidReply }) => void)[] = [];

  constructor() {
    queueMicrotask(() => this.emit({ ready: true }));
  }

  addEventListener(type: string, listener: (event: { data: MermaidReply }) => void): void {
    if (type === "message") this.listeners.push(listener);
  }

  postMessage({ id }: MermaidRequest): void {
    queueMicrotask(() => this.emit({ id, markup: DRAWN_SVG }));
  }

  terminate(): void {}

  private emit(data: MermaidReply): void {
    for (const listener of this.listeners) listener({ data });
  }
}

/** Texts with Mermaid fences, and how many figures the full form draws of them. */
const MERMAID: readonly (readonly [string, string, number])[] = [
  [
    "a Mermaid fence draws its source under the figure's summary",
    "Flow:\n\n```mermaid\ngraph TD\n  A --> B\n```\n\nafter",
    1,
  ],
  [
    "a Mermaid fence in a list item draws its source under the figure's summary",
    "- Flow:\n  ```mermaid\n  graph TD\n    A --> B\n  ```\n- after",
    1,
  ],
  [
    "a Mermaid fence still open at the body's end draws its source alone, as it is no figure yet",
    "Flow:\n\n```mermaid\ngraph TD\n  A --> B",
    0,
  ],
];

for (const [name, markdown, figures] of MERMAID) {
  test(`held text shows the words of the full form: ${name}`, async () => {
    const pageWorker = globalThis.Worker;
    globalThis.Worker = DrawingWorker as unknown as typeof Worker;
    resetMermaidDiagrams();
    try {
      expect(wordsOf(heldWords(markdown))).toEqual(await fullWords(markdown, { figures }));
    } finally {
      resetMermaidDiagrams();
      globalThis.Worker = pageWorker;
    }
  });
}

test("plain prose and its line breaks are kept as written", () => {
  const prose = "First line.\n\nSecond line,\n  indented.\n";
  expect(heldWords(prose)).toBe(prose);
});

/** A read the server has not answered: what a reference whose answer is not cached waits on. */
const stillOut = () => new Promise<never>(() => {});

/** A person, who reads as their login wherever an actor is named. */
const ALICE: Actor = { id: "alice", kind: "user" };
/** A session, whose name is the agent registry's, with the title stamped on its write. */
const PLANNER: Actor = {
  id: "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d",
  kind: "session",
  origin: { session_title: "Release planner" },
};
const COMMENT_ID = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f";
const SESSION_COMMENT_ID = "6f7a8b9c-0d1e-4f2a-9b3c-4d5e6f7a8b9c";
const MISSING_COMMENT_ID = "1d2e3f4a-5b6c-4d7e-8f8a-9b0c1d2e3f4a";
const DELETED_COMMENT_ID = "8a9b0c1d-2e3f-4a4b-9c5d-6e7f8a9b0c1d";
/** Who deleted the deleted post and the deleted document. */
const BOB: Actor = { id: "bob", kind: "user" };
const ASK_ID = "5e6f7a8b-9c0d-4e1f-8a2b-3c4d5e6f7a8b";
const MESSAGE_ID = "4d5e6f7a-8b9c-4d0e-9f1a-2b3c4d5e6f7a";
const DELETED_BLOCK = "dispatch://CORE-1/spec#b-old";
const SPEC_BLOCK = "dispatch://CORE-1/spec#b-intro";
const ANSWER_PART = `dispatch://CORE-1/ask/${ASK_ID}#b-a1`;

/** `error` as the last answer of the read under `queryKey`, over whatever it holds. */
function failRead(cache: QueryClient, queryKey: readonly unknown[], error: ApiError): void {
  cache
    .getQueryCache()
    .build(cache, { queryKey })
    .setState({ error, errorUpdateCount: 1, isInvalidated: true, status: "error" });
}

/** A post's read with the fields a reference reads of it: its author, its marks and its words. */
function post(id: string, author: Actor, edited_at: string | null) {
  return {
    author,
    body: "Hold the deploy.",
    body_tree: displayTree("Hold the deploy."),
    deleted_at: null,
    deleted_by: null,
    edited_at,
    id,
    issue_key: "CORE-1",
  };
}

/** A cache holding what the referenced rows say exists, under the keys their reads cache them;
 *  an issue whose summary is cached from an older answer but which Dispatch last answered does
 *  not exist; and an issue whose summary's last refresh failed with no such answer. */
function seededCache(): QueryClient {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const key of ["CORE-1", "CORE-2", "CORE-3"]) {
    cache.setQueryData(["issue-summary", key], {
      documents: [
        {
          id: "artifact-notes",
          kind: "doc",
          latest_version: 1,
          name: "notes.md",
          primary: false,
          slug: "notes-md",
        },
      ],
      key,
      project: "CORE",
      status: "in_progress",
      title: `Walk the notes ${key}`,
    });
  }
  failRead(
    cache,
    ["issue-summary", "CORE-2"],
    new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-2" })
  );
  failRead(
    cache,
    ["issue-summary", "CORE-3"],
    new ApiError(503, { code: "UNAVAILABLE", error: "the store is down" })
  );
  cache.setQueryData(["doc-summary", "DEMO", "oncall-handbook"], {
    id: "artifact-1",
    kind: "doc",
    latest_version: 2,
    name: "On-call handbook",
    slug: "oncall-handbook",
  });
  cache.setQueryData(["architecture", "CORE"], {
    components: [{ id: "walker", prose: "", title: "The walker" }],
  });
  cache.setQueryData(["agent-artifacts", PLANNER.id, "release-plan"], {
    id: "artifact-plan",
    kind: "doc",
    name: "Release plan",
    slug: "release-plan",
    versions: [{ number: 1 }],
  });
  cache.setQueryData(["users"], [{ login: "alice@example.com" }]);
  cache.setQueryData(["comment", COMMENT_ID], {
    comment: post(COMMENT_ID, ALICE, "2026-11-03T00:00:00Z"),
    replies: [],
  });
  cache.setQueryData(["comment", SESSION_COMMENT_ID], {
    comment: post(SESSION_COMMENT_ID, PLANNER, null),
    replies: [],
  });
  failRead(
    cache,
    ["comment", MISSING_COMMENT_ID],
    new ApiError(404, { code: "NOT_FOUND", error: "no comment" })
  );
  cache.setQueryData(["comment", DELETED_COMMENT_ID], {
    comment: {
      ...post(DELETED_COMMENT_ID, ALICE, null),
      body: "",
      body_tree: undefined,
      deleted_at: "2026-11-04T00:00:00Z",
      deleted_by: BOB,
    },
    replies: [],
  });
  cache.setQueryData(["ask", ASK_ID], {
    ask: {
      answer: { id: "a1", selected: ["Yes"] },
      author: ALICE,
      id: ASK_ID,
      options: [{ id: "o1", label: "Yes" }],
      question: "Ship it?",
      question_tree: displayTree("Ship it?"),
    },
  });
  cache.setQueryData(["references", "to", ANSWER_PART], {
    edges: [],
    node: graphNode({
      block_id: "a1",
      id: `ask/${ASK_ID}#a1`,
      kind: "block",
      made_by: [ALICE],
      text: "Yes",
      text_tree: displayTree("Yes"),
    }),
  });
  cache.setQueryData(["references", "to", SPEC_BLOCK], {
    edges: [],
    node: graphNode({
      block_id: "intro",
      id: "CORE-1/spec#intro",
      kind: "block",
      text: "Walk the **notes** first, then `ship`.",
      text_tree: displayTree("Walk the **notes** first, then `ship`."),
    }),
  });
  cache.setQueryData(["references", "to", DELETED_BLOCK], {
    edges: [],
    node: graphNode({
      block_id: "old",
      id: "CORE-1/spec#old",
      kind: "block",
      text: "The old plan.",
      text_tree: displayTree("The old plan."),
    }),
  });
  failRead(
    cache,
    ["references", "to", DELETED_BLOCK],
    new ApiError(410, {
      code: "ARTIFACT_DELETED",
      deleted_at: "2026-11-04T00:00:00Z",
      deleted_by: BOB,
      error: "the spec is deleted",
    })
  );
  return cache;
}

/** Texts whose references a settled turn resolves, rendered against `seededCache`: the held
 *  text, given the lookup built from that cache, shows the words the full form shows. */
const REFERENCED: readonly (readonly [string, string])[] = [
  [
    "an issue's address draws as its key once its summary is cached",
    "See dispatch://CORE-1 today.",
  ],
  [
    "a link whose words are an issue's address draws as its key, a link of other words as them",
    "[dispatch://CORE-1](dispatch://CORE-1) and [the walk](dispatch://CORE-1)",
  ],
  [
    "a project document's address draws as its name",
    "Read dispatch://DEMO/artifact/oncall-handbook first.",
  ],
  ["a component's address draws as its title", "The dispatch://CORE/component/walker walks."],
  [
    "a reference the cache does not hold stays as written in both forms",
    "See dispatch://CORE-9, [@Planner](dispatch://agent/worker-session) and `dispatch://CORE-1`.",
  ],
  [
    "a reference Dispatch last answered does not exist stays as written, though an older answer is cached",
    "See dispatch://CORE-2 now.",
  ],
  [
    "a reference whose last refresh failed for another reason keeps the name it holds",
    "See dispatch://CORE-3 now.",
  ],
  ["an issue's document draws as its name", "Read dispatch://CORE-1/artifact/notes-md first."],
  [
    "an issue's document its summary does not list, or whose summary is not cached, stays as written",
    "Read dispatch://CORE-1/artifact/gone-md and dispatch://CORE-9/artifact/notes-md.",
  ],
  ["an issue's spec draws as the issue's title", "Read dispatch://CORE-1/spec first."],
  [
    "the spec of an issue whose summary is not cached stays as written",
    "See dispatch://CORE-9/spec.",
  ],
  [
    "an agent conversation's artifact draws as its name",
    `Open dispatch://agent/${PLANNER.id}/artifact/release-plan now.`,
  ],
  [
    "an agent conversation's artifact whose read is not cached stays as written",
    `Open dispatch://agent/${PLANNER.id}/artifact/other-plan now.`,
  ],
  [
    "a person draws as their login, and a mention of them as the mention sign and the login",
    "Ask dispatch://person/alice@example.com or [@Alice](dispatch://person/alice@example.com).",
  ],
  [
    "a person the cached list of people does not hold stays as written",
    "Ask dispatch://person/carol@example.com or [@Carol](dispatch://person/carol@example.com).",
  ],
  [
    "a comment cited by its address draws as its issue, its kind, its author and its edit",
    `See dispatch://CORE-1/comment/${COMMENT_ID} first.`,
  ],
  [
    "a question on a project document draws as the document's name, its kind and its asker",
    `See dispatch://DEMO/artifact/oncall-handbook/ask/${ASK_ID} first.`,
  ],
  [
    "a part of an ask draws as its issue, its part's kind and its maker",
    `See ${ANSWER_PART} first.`,
  ],
  [
    "a post whose read is not cached draws as its issue and its kind, as the full form does before its read answers",
    `See dispatch://CORE-1/message/${MESSAGE_ID} first.`,
  ],
  [
    "a post Dispatch answered does not exist stays as written",
    `See dispatch://CORE-1/comment/${MISSING_COMMENT_ID} first.`,
  ],
  [
    "a deleted comment draws as its citation and the deleted line, naming its deleter",
    `See dispatch://CORE-1/comment/${DELETED_COMMENT_ID} first.`,
  ],
  ["a block of a document draws as the headline of its text", `See ${SPEC_BLOCK} first.`],
  [
    "a block of a document whose read is not cached stays as written",
    "See dispatch://CORE-1/spec#b-later first.",
  ],
  [
    "a block of a deleted document draws as the deleted line, naming its deleter",
    `See ${DELETED_BLOCK} first.`,
  ],
];

/** References whose names the full form reads from the agent registry, which no query-cache
 *  lookup reads: each stays as written in the held text, so these rows hold only while the
 *  registry has not answered, where the full form keeps the words written too. */
const UNNAMED: readonly (readonly [string, string])[] = [
  [
    "a session, a mention of it and a role stay as written",
    `Ask dispatch://agent/${PLANNER.id}, [@Planner](dispatch://agent/${PLANNER.id}) or dispatch://role/reviewer.`,
  ],
];

const READS = [
  "getAgentArtifact",
  "getArchitecture",
  "getAsk",
  "getComment",
  "getIssueCollaborators",
  "getIssueSummary",
  "getKnownSessions",
  "getMessage",
  "getProjectArtifact",
  "getProjectDocumentSummary",
  "getReferenceTargets",
  "getReferences",
  "listAgentStates",
  "listAgents",
  "listUsers",
] as const;

for (const [name, markdown] of [...REFERENCED, ...UNNAMED]) {
  test(`held text names references from the cache the full form reads: ${name}`, async () => {
    const spies = READS.map((read) => spyOn(api, read).mockImplementation(stillOut));
    try {
      const cache = seededCache();
      expect(wordsOf(heldWords(markdown, cachedReferenceNames(cache)))).toEqual(
        await fullWords(markdown, { cache })
      );
    } finally {
      for (const spy of spies) spy.mockRestore();
    }
  });
}

test("held text does not name a post by a session, whose name is the agent registry's", () => {
  const cited = `See dispatch://CORE-1/comment/${SESSION_COMMENT_ID} first.`;
  expect(heldWords(cited, cachedReferenceNames(seededCache()))).toBe(cited);
});
