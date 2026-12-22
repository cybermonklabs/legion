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
