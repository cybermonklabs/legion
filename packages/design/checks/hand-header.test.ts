import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { type DesignViolation, designViolations, themeTokens } from "./index";

const stylesheet = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(stylesheet, "utf8")
);
const probes = "packages/dispatch/web/src/features/design-probe";

// Each row's source is a file of its own, and one scan reads every file. Each file ends as a
// module, so a name in one row's source never resolves to a declaration in another row's file.
const sources = new Map<string, string>();
function source(path: string, text: string): string {
  sources.set(path, `${text}\nexport {};`);
  return path;
}

let found: DesignViolation[] = [];
beforeAll(async () => {
  found = await designViolations(
    [...sources].map(([path, text]) => ({ path, text })),
    theme,
    stylesheet
  );
});

const findingsIn = (path: string) => found.filter(({ file }) => file === path);
const headerLines = (path: string) =>
  findingsIn(path)
    .filter(({ rule }) => rule === "handHeader")
    .map(({ line }) => line);

const wrapped = source(
  `${probes}/AskHeader.tsx`,
  `import { IssueLink, Priority } from "@legion/design/forms";
export function AskHeader() {
  return <header>
    <div><h3>Review the plan</h3></div>
    <section><span><IssueLink href="/issues/CORE-1" issueKey="CORE-1" title="Review the plan" /></span></section>
    <div><Priority value={{level: 1}} /></div>
  </header>;
}`
);

test("a hand-drawn ask header reports its outer header through wrapper elements", () => {
  expect(findingsIn(wrapped).map(({ file, line, rule }) => [file, line, rule])).toEqual([
    [wrapped, 3, "handHeader"],
  ]);
});

const headingRole = source(
  `${probes}/HeadingRole.tsx`,
  `import { Person as Writer } from "@legion/design/forms";
const card = <div role={"heading"} aria-level={3}><span>Ask title <span><Writer value={{kind: "person", name: "Alice"}} /></span></span></div>;`
);

test("a heading role reports a wrapped, aliased attribution form", () => {
  expect(findingsIn(headingRole).map(({ file, line, rule }) => [file, line, rule])).toEqual([
    [headingRole, 2, "handHeader"],
  ]);
});

const implicitHeading = source(
  `${probes}/ImplicitHeading.tsx`,
  `const card = <h3>{ask.title} <AgentName /></h3>;`
);

test("an implicit heading holding an attribution form is a hand-drawn header", () => {
  expect(headerLines(implicitHeading)).toEqual([1]);
});

const headerActions = source(
  `${probes}/HeaderActions.tsx`,
  `import { Button } from "@legion/design/ui";
const card = <header>
  <h3>Card</h3>
  {actions.map((action) => <Button key={action}>Open</Button>)}
</header>;`
);

test("a semantic header can draw actions in an inline callback", () => {
  expect(headerLines(headerActions)).toEqual([2]);
});

const smallest = source(
  `${probes}/SmallestByline.tsx`,
  `const card = <article>
  <div><span><AgentName /></span><span><Timestamp /></span></div>
</article>;`
);

test("the smallest element containing both a person and a time is reported once", () => {
  expect(headerLines(smallest)).toEqual([2]);
});

const resolved = source(
  `${probes}/ResolvedByline.tsx`,
  `import { AskAgent as Author } from "./ask-agent";
export function CardAskHeader() {
  const name = ready && renderAuthor(<><Author /></>);
  const named = name;
  return <article>
    <div><span>{named}</span><span>{short ? <time /> : <Timestamp />}</span></div>
  </article>;
}`
);

test("a byline resolves same-function JSX through aliases, calls and conditionals", () => {
  expect(headerLines(resolved)).toEqual([6]);
});

const inlineMap = source(
  `${probes}/InlineMap.tsx`,
  `const cards = <section>{items.map((item) => (
  <div><SessionName session={item.author} /><Timestamp at={item.created} /></div>
))}</section>;`
);

test("an inline map's byline reports the row rather than its surrounding section", () => {
  expect(headerLines(inlineMap)).toEqual([2]);
});

const chrome = source(
  `${probes}/Chrome.tsx`,
  `import { AgentName as Author } from "./AgentName";
const bar = <header><Link>Dispatch</Link><button type="button">Menu</button></header>;
const words = <div><span>Alice</span><span>Yesterday</span></div>;
const justPerson = <div><Author /><span>Yesterday</span></div>;
const distant = <Author />;
const Other = () => <div>{distant}<Timestamp /></div>;
function Card(Author) {
  const a = b;
  const b = a;
  const named = <Author />;
  return <div>{a}{named}<Timestamp /></div>;
}`
);

test("ordinary app chrome, plain words, shadowing and cycles do not supply a byline", () => {
  expect(headerLines(chrome)).toEqual([]);
});

const bound = source(
  `${probes}/BoundCompositions.tsx`,
  `import { CardHeader as Head } from "@legion/design/compositions";
import * as Design from "@legion/design/compositions";
const approved = <><Head /><Design.Row><div><Person /><Time /></div></Design.Row></>;
const local = <Row><div><Person /><Time /></div></Row>;
function Card(Head) {
  return <Head><div><Person /><Time /></div></Head>;
}`
);

test("only package Row and CardHeader bound to their imported names stop the byline walk", () => {
  expect(headerLines(bound)).toEqual([4, 6]);
});

const unaffected = source(
  `${probes}/Unaffected.tsx`,
  `import * as Design from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { Status } from "@legion/design/forms";
const plain = <header><h1>Page title</h1><nav><a href="/">Home</a></nav></header>;
const lone = <header><span><Status value={{domain: "issue", state: "todo"}} /></span></header>;
const contents = <><Design.CardHeader /><Design.Row><header><h3>Nested</h3><Button>Press</Button></header></Design.Row></>;
const allowed = (
  // design-allow handHeader: no reviewed design (plan E5)
  <header><span><h3>Old card</h3></span><span><Button>Press</Button></span></header>
);`
);
const packaged = source(
  "packages/design/src/compositions/Probe.tsx",
  "<header><h3>Packaged card</h3><Status /></header>"
);

test("ordinary headings, standalone controls, package compositions and reasoned exceptions stay unaffected", () => {
  expect(findingsIn(unaffected)).toEqual([]);
  expect(findingsIn(packaged)).toEqual([]);
});
