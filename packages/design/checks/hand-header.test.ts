import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { designViolations, themeTokens } from "./index";

const stylesheet = join(import.meta.dir, "fixtures/app.css");
const theme = themeTokens(
  readFileSync(join(import.meta.dir, "../src/theme.css"), "utf8"),
  readFileSync(stylesheet, "utf8")
);
const path = "packages/dispatch/web/src/features/design-probe/AskHeader.tsx";
const scan = (text: string, file = path) =>
  designViolations([{ path: file, text }], theme, stylesheet);

test("a hand-drawn ask header reports its outer header through wrapper elements", async () => {
  const findings = await scan(`import { IssueLink, Priority } from "@legion/design/forms";
export function AskHeader() {
  return <header>
    <div><h3>Review the plan</h3></div>
    <section><span><IssueLink href="/issues/CORE-1" issueKey="CORE-1" title="Review the plan" /></span></section>
    <div><Priority value={{level: 1}} /></div>
  </header>;
}`);
  expect(findings.map(({ file, line, rule }) => [file, line, rule])).toEqual([
    [path, 3, "handHeader"],
  ]);
});

test("a heading role reports a wrapped, aliased attribution form", async () => {
  const findings = await scan(`import { Person as Writer } from "@legion/design/forms";
const card = <div role={"heading"} aria-level={3}><span>Ask title <span><Writer value={{kind: "person", name: "Alice"}} /></span></span></div>;`);
  expect(findings.map(({ file, line, rule }) => [file, line, rule])).toEqual([
    [path, 2, "handHeader"],
  ]);
});

const headerLines = async (source: string) =>
  (await scan(source)).filter(({ rule }) => rule === "handHeader").map(({ line }) => line);

test("an implicit heading holding an attribution form is a hand-drawn header", async () => {
  expect(await headerLines(`const card = <h3>{ask.title} <AgentName /></h3>;`)).toEqual([1]);
});

test("a semantic header can draw actions in an inline callback", async () => {
  expect(
    await headerLines(`import { Button } from "@legion/design/ui";
const card = <header>
  <h3>Card</h3>
  {actions.map((action) => <Button key={action}>Open</Button>)}
</header>;`)
  ).toEqual([2]);
});

test("the smallest element containing both a person and a time is reported once", async () => {
  expect(
    await headerLines(`const card = <article>
  <div><span><AgentName /></span><span><Timestamp /></span></div>
</article>;`)
  ).toEqual([2]);
});

test("a byline resolves same-function JSX through aliases, calls and conditionals", async () => {
  expect(
    await headerLines(`import { AskAgent as Author } from "./ask-agent";
export function CardAskHeader() {
  const name = ready && renderAuthor(<><Author /></>);
  const named = name;
  return <article>
    <div><span>{named}</span><span>{short ? <time /> : <Timestamp />}</span></div>
  </article>;
}`)
  ).toEqual([6]);
});

test("an inline map's byline reports the row rather than its surrounding section", async () => {
  expect(
    await headerLines(`const cards = <section>{items.map((item) => (
  <div><SessionName session={item.author} /><Timestamp at={item.created} /></div>
))}</section>;`)
  ).toEqual([2]);
});

test("a member read follows its object but never resolves its member name as a local", async () => {
  expect(
    await headerLines(`export function Card({ item }) {
  const author = <AgentName />;
  const parts = { who: <AgentName /> };
  return <section>
    <div>{item.author}<Timestamp /></div>
    <div>{parts.who}<Timestamp /></div>
  </section>;
}`)
  ).toEqual([6]);
});

test("ordinary app chrome, plain words, shadowing and cycles do not supply a byline", async () => {
  expect(
    await headerLines(`import { AgentName as Author } from "./AgentName";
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
}`)
  ).toEqual([]);
});

test("only package Row and CardHeader bound to their imported names stop the byline walk", async () => {
  expect(
    await headerLines(`import { CardHeader as Head } from "@legion/design/compositions";
import * as Design from "@legion/design/compositions";
const approved = <><Head /><Design.Row><div><Person /><Time /></div></Design.Row></>;
const local = <Row><div><Person /><Time /></div></Row>;
function Card(Head) {
  return <Head><div><Person /><Time /></div></Head>;
}`)
  ).toEqual([4, 6]);
});

test("ordinary headings, standalone controls, package compositions and reasoned exceptions stay unaffected", async () => {
  const text = `import * as Design from "@legion/design/compositions";
import { Button } from "@legion/design/ui";
import { Status } from "@legion/design/forms";
const plain = <header><h1>Page title</h1><nav><a href="/">Home</a></nav></header>;
const lone = <header><span><Status value={{domain: "issue", state: "todo"}} /></span></header>;
const contents = <><Design.CardHeader /><Design.Row><header><h3>Nested</h3><Button>Press</Button></header></Design.Row></>;
const allowed = (
  // design-allow handHeader: no reviewed design (plan E5)
  <header><span><h3>Old card</h3></span><span><Button>Press</Button></span></header>
);`;
  expect(await scan(text)).toEqual([]);
  expect(
    await scan(
      "<header><h3>Packaged card</h3><Status /></header>",
      "packages/design/src/compositions/Probe.tsx"
    )
  ).toEqual([]);
});
