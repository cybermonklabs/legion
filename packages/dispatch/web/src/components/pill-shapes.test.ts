import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import * as ts from "typescript";

import { stripComments } from "../__tests__/strip-comments";

/**
 * One shape for every pill, defined under `components/` (INFRA-7677, F-dispatch-web-133).
 *
 * A pill is the full-radius shape with its words inside it: a label, a status, a count, a mark, a
 * toggle. `components/Pill.tsx` and `components/Chip.tsx` define its shapes once, so every pill
 * has the same padding, type and line, and a change to a shape is a change to one file. A page
 * that writes `rounded-full` and a padding of its own compiles, passes its own tests and looks
 * almost right, and the next page copies it with one class changed. This is the test that
 * refuses it.
 *
 * It reads every `.ts` and `.tsx` file of `web/src` but the unit tests, every `__tests__`
 * directory, and `components/` and `theme/`, where the shared shapes and their colours are
 * defined (`collectSourcePaths`). Comments are stripped first (`__tests__/strip-comments.ts`), so
 * a comment may name the classes this refuses. TypeScript then finds each string literal, JSX
 * attribute string and template literal of the file. A template literal is read whole, its parts
 * joined across each `${…}` and across its lines, since the formatter breaks a long class string
 * over several lines; a literal inside a `${…}` is read on its own (`classLiterals`). A literal
 * that holds `rounded-full` and a horizontal padding (`px-`, `pl-`, `pr-`, `ps-`, `pe-`), each
 * with any variant, important mark, negative sign or arbitrary value, is a pill written by hand
 * (`isPillClasses`), refused at the line where the literal starts. A round shape that is no pill
 * and still takes a horizontal padding is left alone by its exact text in its own file, with its
 * reason (`PILL_EXEMPTIONS`).
 *
 * Its one known limit: it reads each literal alone, so a pill whose `rounded-full` and padding
 * come from two separate literals or variables, joined where it is drawn, is not seen.
 * `e2e/pill-shapes.e2e.ts` reads the drawn page for that case.
 */

const WEB_SRC = join(import.meta.dir, "..");

/** A class string the guard leaves alone: its file under `web/src`, its text exactly as written
 *  between its quotes or backticks (each `${…}` included), and why it draws no pill. */
interface PillExemption {
  readonly file: string;
  readonly text: string;
  readonly reason: string;
}

/** A file the guard reads: its path under `web/src`, and its text as it stands on disk. */
interface SourceFile {
  readonly path: string;
  readonly source: string;
}

/**
 * The class strings that hold `rounded-full` and a horizontal padding and draw no pill. It holds
 * only shapes that are not pills (a dot, an avatar, a round icon button, a switch track, a bar),
 * each with its reason: a pill takes its shape from `components/Pill.tsx` or
 * `components/Chip.tsx` instead. An entry covers one class string of its own file, and an entry
 * that covers none is refused.
 */
const PILL_EXEMPTIONS: readonly PillExemption[] = [];

const PILL_REFUSAL =
  "writes a pill by hand (`rounded-full` with a horizontal padding) — take its shape from `components/Pill.tsx` or `components/Chip.tsx`";

/** Every source file under `dir`, by its path under `web/src`, which `prefix` starts: no unit
 *  test, no file of a `__tests__` directory, and no file of `components/` or `theme/`, the
 *  top-level directories that define the shared shapes and their colours. */
function collectSourcePaths(dir: string, prefix = ""): string[] {
  const paths: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = `${prefix}${entry.name}`;
    if (entry.isDirectory()) {
      const shared = prefix === "" && (entry.name === "components" || entry.name === "theme");
      if (!shared && entry.name !== "__tests__") {
        paths.push(...collectSourcePaths(join(dir, entry.name), `${path}/`));
      }
      continue;
    }
    const isSource = entry.name.endsWith(".ts") || entry.name.endsWith(".tsx");
    const isUnitTest = entry.name.endsWith(".test.ts") || entry.name.endsWith(".test.tsx");
    if (isSource && !isUnitTest) {
      paths.push(path);
    }
  }
  return paths;
}

const SOURCE_PATHS = collectSourcePaths(WEB_SRC).sort();

/** One string or template literal of a file: its text as written between its delimiters, which
 *  an exemption names; the class string it holds, a template's parts joined with a space across
 *  each `${…}`; and the line it starts on, counted from 1. */
interface ClassLiteral {
  readonly written: string;
  readonly classes: string;
  readonly line: number;
}

/** Every string literal, JSX attribute string and template literal of `source`, in the order
 *  they start, its comments stripped first. A template's `${…}` is no part of its class string:
 *  a literal inside one is a literal of its own. */
function classLiterals(path: string, source: string): ClassLiteral[] {
  const file = ts.createSourceFile(path, stripComments(source, path), {
    jsDocParsingMode: ts.JSDocParsingMode.ParseNone,
    languageVersion: ts.ScriptTarget.Latest,
  });
  const literals: ClassLiteral[] = [];
  const add = (node: ts.Node, classes: string): void => {
    const start = node.getStart(file);
    literals.push({
      classes,
      line: file.getLineAndCharacterOfPosition(start).line + 1,
      // Stripping keeps every offset, so the text as written is read off the file on disk.
      written: source.slice(start + 1, node.getEnd() - 1),
    });
  };
  const visit = (node: ts.Node): void => {
    if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)) {
      add(node, node.text);
      return;
    }
    if (ts.isTemplateExpression(node)) {
      add(
        node,
        [node.head.text, ...node.templateSpans.map(({ literal }) => literal.text)].join(" ")
      );
      for (const { expression } of node.templateSpans) visit(expression);
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return literals;
}

/** The utility a class token sets: the token with its variants taken off (everything up to its
 *  last `:` outside square brackets and parentheses, as `md:`, `hover:` and `[&>*]:`), then its
 *  important mark, before or after, and its negative sign. `md:-px-1` and `[&>*]:px-2!` set
 *  `px-1` and `px-2`. */
function utilityOf(token: string): string {
  let depth = 0;
  let start = 0;
  for (let index = 0; index < token.length; index++) {
    const character = token[index];
    if (character === "[" || character === "(") depth++;
    else if ((character === "]" || character === ")") && depth > 0) depth--;
    else if (character === ":" && depth === 0) start = index + 1;
  }
  return token.slice(start).replace(/^!?-?/, "").replace(/!$/, "");
}

const HORIZONTAL_PADDING = /^(?:px|pl|pr|ps|pe)-/;

/** Whether a class string draws a pill: it holds `rounded-full` and a horizontal padding. */
function isPillClasses(classes: string): boolean {
  const utilities = classes.split(/\s+/).map(utilityOf);
  return (
    utilities.includes("rounded-full") &&
    utilities.some((utility) => HORIZONTAL_PADDING.test(utility))
  );
}

/** The refusal of a pill written by hand at `path`'s `line`. */
function refusal(path: string, line: number): string {
  return `${path}:${line} ${PILL_REFUSAL}`;
}

/** Every refusal `files` earn against `exemptions`: each pill written by hand that no entry
 *  covers, as `<path>:<line>`, then each entry that gives no reason or covers no pill of its
 *  file. An entry covers the first pill of its file whose text it holds and no entry before it
 *  covers; an entry with no reason covers nothing. */
function pillRefusals(
  files: readonly SourceFile[],
  exemptions: readonly PillExemption[]
): string[] {
  const pills = files.flatMap(({ path, source }) =>
    classLiterals(path, source)
      .filter(({ classes }) => isPillClasses(classes))
      .map((literal) => ({ ...literal, path }))
  );
  const covered = new Set<(typeof pills)[number]>();
  const refusedEntries: string[] = [];
  for (const { file, text, reason } of exemptions) {
    if (reason.trim() === "") {
      refusedEntries.push(`${file}: the exempt entry \`${text}\` gives no reason`);
      continue;
    }
    const pill = pills.find(
      (candidate) =>
        candidate.path === file && candidate.written === text && !covered.has(candidate)
    );
    if (pill === undefined) {
      refusedEntries.push(
        `${file}: the exempt entry \`${text}\` matches no hand-written pill there — ${reason}`
      );
      continue;
    }
    covered.add(pill);
  }
  return [
    ...pills.filter((pill) => !covered.has(pill)).map(({ path, line }) => refusal(path, line)),
    ...refusedEntries,
  ];
}

/** A probe component whose one span takes `className`, an attribute value with its delimiters,
 *  on the probe's third line. */
function probeSpan(className: string): string {
  return [
    "export const Probe = () => (",
    "  <span",
    `    className=${className}`,
    "  />",
    ");",
  ].join("\n");
}

describe("no file outside components/ and theme/ writes a pill of its own", () => {
  test("reads every source file of web/src outside components/ and theme/", () => {
    // Made apart from the walk, so a walk that skipped a directory or a kind of file fails here.
    const expected = Array.from(new Bun.Glob("**/*.{ts,tsx}").scanSync(WEB_SRC))
      .filter((path) => {
        const parts = path.split("/");
        return (
          parts[0] !== "components" &&
          parts[0] !== "theme" &&
          !parts.includes("__tests__") &&
          !path.endsWith(".test.ts") &&
          !path.endsWith(".test.tsx")
        );
      })
      .sort();
    expect(SOURCE_PATHS).toEqual(expected);
    const entries = ["api/", "features/", "hooks/", "lib/", "app.tsx", "main.tsx"];
    const unread = entries.filter(
      (entry) => !SOURCE_PATHS.some((path) => path === entry || path.startsWith(entry))
    );
    expect(unread).toEqual([]);
  });

  test("passes what is not a hand-written pill", () => {
    const path = "features/inbox/Probe.tsx";
    const cases = [
      ["the shared pill", "export const Probe = () => <Pill>x</Pill>;"],
      ["a line comment", "// rounded-full px-2\nexport const Probe = () => null;"],
      ["a block comment", "/* rounded-full px-2 */\nexport const Probe = () => null;"],
      ["a dot", probeSpan('"size-2 rounded-full"')],
      ["a round shape with no horizontal padding", probeSpan('"rounded-full py-1"')],
      ["a padded shape that is not round", probeSpan('"rounded-lg px-2"')],
      [
        "the radius and the padding in two separate literals",
        [
          'const round = "rounded-full";',
          'const padded = "px-2";',
          `export const Probe = () => <span className={\`\${round} \${padded}\`} />;`,
        ].join("\n"),
      ],
      ["a shared class string", probeSpan('{pillClassName("label")}')],
    ] as const;
    expect(cases.map(([what, source]) => [what, pillRefusals([{ path, source }], [])])).toEqual(
      cases.map(([what]) => [what, []])
    );
  });

  test("refuses each form of a hand-written pill, at the line its string starts", () => {
    const cases: readonly (readonly [string, string, string, number])[] = [
      [
        "a span in a new file",
        "features/inbox/PlantedPill.tsx",
        [
          "export function PlantedPill() {",
          '  return <span className="rounded-full px-2 py-0.5 text-xs">x</span>;',
          "}",
        ].join("\n"),
        2,
      ],
      ["its padding first", "features/inbox/ProbeOrder.tsx", probeSpan('"px-2 rounded-full"'), 3],
      [
        "a padding on each side",
        "features/inbox/ProbeSides.tsx",
        probeSpan('"rounded-full py-px pr-2.5 pl-1"'),
        3,
      ],
      ["a left padding alone", "features/inbox/ProbeLeft.tsx", probeSpan('"rounded-full pl-1"'), 3],
      [
        "a right padding alone",
        "features/inbox/ProbeRight.tsx",
        probeSpan('"rounded-full pr-2.5"'),
        3,
      ],
      [
        "a start padding alone",
        "features/inbox/ProbeStart.tsx",
        probeSpan('"rounded-full ps-2"'),
        3,
      ],
      ["an end padding alone", "features/inbox/ProbeEnd.tsx", probeSpan('"rounded-full pe-2"'), 3],
      [
        "a breakpoint variant",
        "features/inbox/ProbeBreakpoint.tsx",
        probeSpan('"rounded-full md:px-2"'),
        3,
      ],
      [
        "a state variant",
        "features/inbox/ProbeHover.tsx",
        probeSpan('"rounded-full hover:px-3"'),
        3,
      ],
      [
        "an arbitrary variant",
        "features/inbox/ProbeChildren.tsx",
        probeSpan('"rounded-full [&>*]:px-2"'),
        3,
      ],
      [
        "an arbitrary value",
        "features/inbox/ProbeArbitrary.tsx",
        probeSpan('"rounded-full px-[3px]"'),
        3,
      ],
      [
        "a negative padding",
        "features/inbox/ProbeNegative.tsx",
        probeSpan('"rounded-full -px-1"'),
        3,
      ],
      [
        "an important mark before",
        "features/inbox/ProbeImportant.tsx",
        probeSpan('"rounded-full !px-2"'),
        3,
      ],
      [
        "an important mark after",
        "features/inbox/ProbeImportantAfter.tsx",
        probeSpan('"rounded-full px-2!"'),
        3,
      ],
      [
        "a template over three lines",
        "features/inbox/ProbeLines.tsx",
        [
          "export const Probe = () => (",
          "  <span",
          "    className={`inline-flex rounded-full",
          "      items-center text-xs",
          "      px-2 py-1`}",
          "  />",
          ");",
        ].join("\n"),
        3,
      ],
      [
        "a template with an expression between the two",
        "features/inbox/ProbeExpression.tsx",
        probeSpan(`{\`rounded-full \${tone} px-2\`}`),
        3,
      ],
      [
        "a literal nested in a template's expression, refused once",
        "features/inbox/ProbeNested.tsx",
        [
          "export const Probe = ({ on }: { on: boolean }) => (",
          "  <span",
          "    className={`inline-flex text-xs ${",
          '      on ? "rounded-full px-2" : "rounded-lg px-2"',
          "    }`}",
          "  />",
          ");",
        ].join("\n"),
        4,
      ],
      [
        "a module const",
        "features/inbox/probe-classes.ts",
        [
          'import { badgeLow } from "../../theme/classes";',
          "",
          `export const PROBE_PILL = \`rounded-full px-2 py-0.5 \${badgeLow.bg} \${badgeLow.text}\`;`,
        ].join("\n"),
        3,
      ],
    ];
    expect(
      cases.map(([what, path, source]) => [what, pillRefusals([{ path, source }], [])])
    ).toEqual(cases.map(([what, path, , line]) => [what, [refusal(path, line)]]));
  });

  test("an exempt entry covers one class string of its own file, and one that matches none is refused", () => {
    const path = "features/inbox/ProbeSwitch.tsx";
    const text = "relative inline-flex h-5 w-9 rounded-full px-0.5";
    const reason = "a switch track: its padding places the knob, and it holds no words";
    const track = (file: string): SourceFile => ({ path: file, source: probeSpan(`"${text}"`) });
    const entry: PillExemption = { file: path, reason, text };
    const cases: readonly (readonly [string, readonly SourceFile[], PillExemption, string[]])[] = [
      ["its class string, once", [track(path)], entry, []],
      [
        "a second identical class string in its file",
        [
          {
            path,
            source: [
              "export const Probe = () => (",
              "  <>",
              `    <span className="${text}" />`,
              `    <span className="${text}" />`,
              "  </>",
              ");",
            ].join("\n"),
          },
        ],
        entry,
        [refusal(path, 4)],
      ],
      [
        "the same class string in another file",
        [track(path), track("features/inbox/ProbeOtherSwitch.tsx")],
        entry,
        [refusal("features/inbox/ProbeOtherSwitch.tsx", 3)],
      ],
      [
        "an entry whose class string its file does not hold",
        [{ path, source: "export const Probe = () => <Pill>x</Pill>;" }],
        entry,
        [`${path}: the exempt entry \`${text}\` matches no hand-written pill there — ${reason}`],
      ],
      [
        "an entry with an empty reason",
        [track(path)],
        { ...entry, reason: "" },
        [refusal(path, 3), `${path}: the exempt entry \`${text}\` gives no reason`],
      ],
      [
        "an entry with a blank reason",
        [track(path)],
        { ...entry, reason: "  " },
        [refusal(path, 3), `${path}: the exempt entry \`${text}\` gives no reason`],
      ],
    ];
    expect(
      cases.map(([what, files, exemption]) => [what, pillRefusals(files, [exemption])])
    ).toEqual(cases.map(([what, , , refused]) => [what, refused]));
  });

  test("no file outside components/ and theme/ writes a pill by hand", () => {
    console.log(`pill-shapes: ${PILL_EXEMPTIONS.length} exempt entries`);
    const files = SOURCE_PATHS.map((path) => ({
      path,
      source: readFileSync(join(WEB_SRC, path), "utf8"),
    }));
    expect(pillRefusals(files, PILL_EXEMPTIONS)).toEqual([]);
  });
});
