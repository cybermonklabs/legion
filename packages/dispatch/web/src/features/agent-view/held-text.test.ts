import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { MarkdownBody } from "../refs/MarkdownBody";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { heldWords } from "./held-text";
import { cachedReferenceNames } from "./held-text-references";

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
  DIV: true,
  DL: true,
  DT: true,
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
 *  (`MarkdownText`). Without `cache` its references are unread (`resolveReferences: false`), so
 *  a reference reads as its written words, as it does in the held text with no lookup; with
 *  `cache` they resolve against what it holds, as a settled turn's do. */
async function fullWords(markdown: string, cache?: QueryClient): Promise<string[]> {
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
    await waitFor(() => expect(body.hasAttribute("data-markdown-pending")).toBe(false));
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
    "a Mermaid fence draws what its figure and its source show",
    "Flow:\n\n```mermaid\ngraph TD\n  A --> B\n```\n\nafter",
  ],
  ["CRLF line ends are line ends", "a\r\n**b**\r\n\r\n- c\r\n```\r\n**d**\r\n```"],
  ["tabs indent code and part words", "\tcode **tab**\n\npara\twith **tab**\n-\titem"],
];

for (const [name, markdown] of CASES) {
  test(`held text shows the words of the full form: ${name}`, async () => {
    expect(wordsOf(heldWords(markdown))).toEqual(await fullWords(markdown));
  });
}

test("plain prose and its line breaks are kept as written", () => {
  const prose = "First line.\n\nSecond line,\n  indented.\n";
  expect(heldWords(prose)).toBe(prose);
});

/** A read the server has not answered: what a reference whose answer is not cached waits on. */
const stillOut = () => new Promise<never>(() => {});

/** A cache holding what the referenced rows say exists, under the keys their reads cache them:
 *  an issue's summary, a project document's summary and a project's architecture; and an issue
 *  whose summary is cached from an older answer but whose last read failed. */
function seededCache(): QueryClient {
  const cache = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  for (const key of ["CORE-1", "CORE-2"]) {
    cache.setQueryData(["issue-summary", key], {
      documents: [],
      key,
      project: "CORE",
      status: "in_progress",
      title: `Walk the notes ${key}`,
    });
  }
  cache
    .getQueryCache()
    .find({ queryKey: ["issue-summary", "CORE-2"] })
    ?.setState({
      error: new ApiError(404, { code: "NOT_FOUND", error: "no issue CORE-2" }),
      status: "error",
    });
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
    "a reference whose last read failed stays as written, though an older answer is cached",
    "See dispatch://CORE-2 now.",
  ],
];

for (const [name, markdown] of REFERENCED) {
  test(`held text names references from the cache the full form reads: ${name}`, async () => {
    const reads = [
      "getAgentArtifact",
      "getArchitecture",
      "getAsk",
      "getComment",
      "getIssueSummary",
      "getKnownSessions",
      "getMessage",
      "getProjectArtifact",
      "getProjectDocumentSummary",
      "getReferences",
      "listAgentStates",
      "listAgents",
      "listUsers",
    ] as const;
    const spies = reads.map((read) => spyOn(api, read).mockImplementation(stillOut));
    try {
      const cache = seededCache();
      expect(wordsOf(heldWords(markdown, cachedReferenceNames(cache)))).toEqual(
        await fullWords(markdown, cache)
      );
    } finally {
      for (const spy of spies) spy.mockRestore();
    }
  });
}
