import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import ts from "typescript";
import { moduleIdentity } from "../../web/scripts/census/list-parts/module-identity";
import { valueAnalysis } from "../../web/scripts/census/list-parts/value-analysis";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, json, type Tree } from "./committed-tree";

// Every row runs the real census command over its own committed source tree. The small tables
// retain the eleven definitions and four views, but name only the members and exceptions the
// row needs. The ledger row also exercises every production-table destination and consumer.
const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-list-parts");
const prefix = "packages/dispatch/web/src/";
const tableFile = `${prefix}components/list/parts.json`;
const ids = [
  "controls",
  "list-frame",
  "inbox-row-frame",
  "issue-row",
  "issue-card",
  "status",
  "priority",
  "urgency",
  "holder",
  "labels",
  "age",
];
type Part = {
  part: string;
  files: string[];
  names: string[];
  retiredNames: string[];
  forms: string[];
  signals: { module: string; names: string[] | "*" }[];
  privateNames?: string[];
  words?: { module: string; names: string[] | "*" }[];
  drawing?: string[];
};
type Exception = {
  file: string;
  part: string;
  rule: string;
  reason: string;
  elements: { kind: string; text: string; within?: string }[];
};
type Table = {
  parts: Part[];
  views: { view: string; files: string[]; expected: string[] }[];
  inventory: { file: string; parts: string[] }[];
  exceptions: Exception[];
};
type Fixture = { table: Table; files: Record<string, string> };
const productionTable: Table = JSON.parse(
  readFileSync(new URL("../../web/src/components/list/parts.json", import.meta.url), "utf8")
);

/** The `box` the Inbox hands its `ListFrame` (`features/inbox/Inbox.tsx`), with the class that
 *  scrolls the list in columns mode. */
const INBOX_FRAME_BOX =
  '{"aria-label": "Inbox list", className: mode === "columns" ? "-ml-5 min-w-0 flex-1 overflow-y-auto pr-1 pb-[var(--inbox-selection-bar-top,0px)] pl-5" : phonePage ? undefined : "pb-[var(--inbox-selection-bar-top,0px)]", "data-testid": "inbox-list", element: "section", ref: listScroller, style: mode === "columns" ? {overflowAnchor: "none"} : undefined}';

function exceptionOf(table: Table, file: string): Exception {
  const exception = table.exceptions.find((exception) => exception.file === file);
  if (!exception) throw new Error(`no fixture exception for ${file}`);
  return exception;
}
function viewOf(table: Table, name: string): Table["views"][number] {
  const view = table.views.find((view) => view.view === name);
  if (!view) throw new Error(`unknown fixture view ${name}`);
  return view;
}

function imports(table: Table, file: string, parts: string[]): string {
  return parts
    .map((id) => {
      const part = table.parts.find((part) => part.part === id);
      if (!part) throw new Error(`unknown fixture part ${id}`);
      const target = posix.relative(posix.dirname(file), part.files[0]).replace(/\.tsx?$/, "");
      return `import { ${part.names[0]} } from "${target.startsWith(".") ? target : `./${target}`}";\nvoid ${part.names[0]};\n`;
    })
    .join("");
}

/** A fixture owns its table and every source string; no row mutates another row's tree. */
function fixture(ledger = false): Fixture {
  const table = structuredClone(productionTable);
  if (!ledger) {
    table.inventory = [{ file: "features/consumer/Consumer.tsx", parts: ["status"] }];
    table.exceptions = [];
  }
  const files: Record<string, string> = {};
  for (const part of table.parts) {
    for (const [index, file] of part.files.entries()) {
      files[file] = part.names
        .filter((_, name) => name % part.files.length === index)
        .map((name) => `export const ${name} = 1;\n`)
        .join("");
    }
    files[part.files[0]] +=
      `export const Root${ids.indexOf(part.part)} = () => <span data-list-part="${part.part}" data-list-form="${part.forms[0]}"/>;\n`;
  }
  for (const member of table.inventory)
    files[member.file] = imports(table, member.file, member.parts);
  const viewRoots = {
    "issues-tab": "features/project/IssuesTable.tsx",
    board: "features/project/IssueBoard.tsx",
    inbox: "features/inbox/Inbox.tsx",
  };
  for (const [name, file] of Object.entries(viewRoots))
    files[file] = imports(table, file, [
      ...new Set([
        ...viewOf(table, name).expected,
        ...(table.inventory.find((member) => member.file === file)?.parts ?? []),
      ]),
    ]);
  if (ledger) {
    files["components/Chip.tsx"] =
      'import { askBlockPill } from "../theme/classes";\ntype ChipTone = "neutral" | keyof typeof askBlockPill;\nconst chipColours = {\n' +
      exceptionOf(table, "components/Chip.tsx")
        .elements.filter((element) => element.within === "chipColours")
        .map((element) => `${element.text},`)
        .join("\n") +
      "\n};\n";
    files["components/Pill.tsx"] =
      `import { statusPill } from "../theme/classes";\nconst pillTones = { status: \`\${statusPill.bg} \${statusPill.text}\` };\n`;
    files["features/inbox/BlockedOnYou.tsx"] =
      `import { compactAgeWords } from "../../components/list/relative-time";\nexport function blockedOnYouText(oldest) { return \`Blocked on you: \${compactAgeWords(oldest)}\`; }\n`;
    for (const file of [
      "features/inbox/ComposeDialog.tsx",
      "features/inbox/InboxDrawer.tsx",
      "features/inbox/PaneDocument.tsx",
      "features/inbox/PhoneReadingView.tsx",
    ])
      files[file] =
        `export const Surface = () => <div ${exceptionOf(table, file).elements[0].text}/>;\n`;
    files["features/ask-body/EarlierApproval.tsx"] =
      `export const Approval = () => ${exceptionOf(table, "features/ask-body/EarlierApproval.tsx").elements[0].text}date</time>;\n`;
    files["features/steps/StepsTab.tsx"] =
      "export function Time({at}) { if (!at) return <time>{at}</time>; return <time dateTime={at} title={date.toLocaleString()}>date</time>; }\n";
    files["components/list/holder.tsx"] +=
      `const takeableInstant = ${exceptionOf(table, "components/list/holder.tsx").elements[0].text}date</time>;\n`;
    // The ledger's compliant migrated shapes, not merely imports with no drawing.
    files["features/issue/IssueLabels.tsx"] +=
      '\nimport { EditorLabels } from "../../components/list/labels";\nexport const IssueLabels = ({page}) => page === null ? <EditorLabels chip="default"/> : <EditorLabels chip="details"/>;\n';
    files["features/issue-page/IssueMargin.tsx"] +=
      '\nimport { IssueLabels } from "../issue/IssueLabels";\nexport const Details = () => <IssueLabels chip="details" variant="rail"/>;\n';
    files["features/issue-page/IssuePropertiesRow.tsx"] +=
      '\nimport { HeaderLabelChip } from "../../components/list/labels";\nconst selector = "[data-header-label]";\nexport const Header = ({labels}) => labels.slice(0, 3).map(label => <HeaderLabelChip key={label} label={label}/>);\n';
    files["features/doc/typed-block-drawing.ts"] +=
      '\nimport { urgencyAccent, urgencyTint, urgencyMarks } from "../../components/list/urgency-words";\nexport const askBlockShell = urgency => ({ class: urgencyAccent(urgency, "main") + urgencyTint(urgency), stamps: {...urgencyMarks("accent")} });\n';
    files["features/inbox/Inbox.tsx"] +=
      `\nimport { ListFrame } from "../../components/list/ListFrame";\nimport { ShortRowFrame } from "../../components/list/InboxRowFrame";\nexport const Inbox = () => <ListFrame box={${INBOX_FRAME_BOX}}><ShortRowFrame/></ListFrame>;\n`;
    files["components/list/status.tsx"] +=
      'import {statusPill, statusPillDot} from "../../theme/classes"; export const statusDrawing = () => <span className={statusPill.bg}><i className={statusPillDot}/></span>;\n';
    files["components/list/priority.tsx"] +=
      'import {priorityBadge} from "../../theme/classes"; export const priorityDrawing = () => <span className={priorityBadge[1]}/>;\n';
    files["components/list/urgency.tsx"] +=
      'import {askBlockPill, askUrgencyAccent, askBlockTint} from "../../theme/classes"; export const urgencyDrawing = () => <article className={askUrgencyAccent.high + askBlockTint.high}><span className={askBlockPill.high.bg}/></article>;\n';
    files["components/list/ListFrame.tsx"] +=
      'import {useVirtualizer} from "@tanstack/react-virtual"; import {ViewportAnchor} from "../../features/shell/ViewportAnchor"; export const frameDrawing = () => <section className="overflow-y-auto"><ViewportAnchor><ul/></ViewportAnchor></section>; const windowRows = useVirtualizer({});\n';
    files["components/list/age.tsx"] +=
      'import {ageText} from "@legion/contracts/elapsed-text"; export const ageDrawing = () => <time>{ageText(elapsed)}</time>;\n';
    files["components/list/holder.tsx"] +=
      'import {AgentName} from "../../features/refs/AgentName"; import {Timestamp} from "./age"; export const holderDrawing = () => <><AgentName actor={claim.actor}/><Timestamp at={at}/></>;\n';
    files["components/list/labels.tsx"] +=
      'import {CappedGroup} from "../CappedGroup"; import {LabelPill} from "../Pill"; export const labelsDrawing = ({labels}) => <CappedGroup name="labels">{labels.map(label => <LabelPill data-header-label="">{label}</LabelPill>)}</CappedGroup>;\n';
    files["components/list/InboxRowFrame.tsx"] +=
      'import {Timestamp, CompactAge} from "./age"; import {PriorityTag} from "./priority"; import {UrgencyBadge} from "./urgency"; export const rowDrawing = () => <article><PriorityTag/><UrgencyBadge/><CompactAge/><Timestamp/></article>;\n';
  }
  return { table, files };
}
function treeOf({ table, files }: Fixture): Tree {
  return {
    ...Object.fromEntries(Object.entries(files).map(([file, text]) => [prefix + file, text])),
    [tableFile]: json(table),
  };
}
async function census(tree: Tree): Promise<{ code: number; output: string; hits: string[] }> {
  const repo = committed(scratch, tree);
  const { code, stdout, stderr } = await runBounded({
    argv: [process.execPath, script, "--group", "list-parts"],
    bound: "short",
    cwd: join(repo, "packages/dispatch"),
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return {
    code,
    output: stdout,
    hits: stdout.split("\n").filter((line) => line.startsWith("hit ")),
  };
}

test(
  "a clean tree lists all eleven parts",
  async () => {
    const built = fixture(true);
    expect(built.table.parts.map((part) => part.part)).toEqual(ids);
    const result = await census(treeOf(built));
    expect(result.hits).toEqual([]);
    expect(result.code, result.output).toBe(0);
    expect(result.output.split("\n").filter((line) => line.startsWith("definition "))).toHaveLength(
      11
    );
    for (const id of ids) expect(result.output).toContain(`definition ${id}: components/list/`);
    for (const member of built.table.inventory)
      expect(result.output).toContain(`member ${member.file} takes `);
    expect(result.output).toContain("count list parts defined: 11");
    expect(result.output).toContain(`count inventory members: ${built.table.inventory.length}`);
    expect(result.output).toContain("count exceptions used: 10");
    expect(result.output).toContain("view issues-list: not at this head");
  },
  rowLimit("short")
);

for (const [name, delegated] of [
  ["a member that draws a part through another member of that part takes it", true],
  [
    "a member that reaches a part only through a feature file that is no member of that part fails",
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const margin = "features/issue-page/IssueMargin.tsx";
      const editor = "features/issue/IssueLabels.tsx";
      built.table.inventory = [
        { file: margin, parts: ["labels"] },
        { file: editor, parts: delegated ? ["labels"] : ["status"] },
      ];
      built.files[margin] =
        'import { IssueLabels } from "../issue/IssueLabels"; export const Details = () => <IssueLabels chip="details"/>;';
      built.files[editor] =
        `${imports(built.table, editor, ["status"])}\n` +
        'import { EditorLabels } from "../../components/list/labels"; export const IssueLabels = () => <EditorLabels chip="details"/>;';
      const result = await census(treeOf(built));
      if (delegated) {
        expect(result.hits).toEqual([]);
        expect(result.code, result.output).toBe(0);
        expect(result.output).toContain(
          `member ${margin} takes labels: ${margin} -> ${editor} -> components/list/labels.tsx`
        );
      } else {
        expect(result.code, result.output).toBe(1);
        expect(result.hits).toEqual([
          `hit ${margin}: member-misses-part labels: inventory requires labels`,
        ]);
      }
    },
    rowLimit("short")
  );

// A negative control: IssueBoard.tsx defines its own status mark. A column head drawn as a pill
// of the board's own, with no raw tone and no StatusPill, beside the board's rail that takes the
// status mark, is that fault: the census names it in IssueBoard.tsx. The same board drawing its
// column head with StatusPill passes.
for (const [name, own] of [
  ["a board whose column head draws StatusPill beside its rail passes", false],
  [
    "a board whose column head draws a status pill of its own beside a rail that takes the status mark fails",
    true,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      const rail = "features/project/CollapsedColumn.tsx";
      built.table.inventory = [
        { file: board, parts: ["status"] },
        { file: rail, parts: ["status"] },
      ];
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      built.files[rail] =
        `${imports(built.table, rail, ["status"])}export const CollapsedColumn = () => null;\n`;
      const head = own
        ? '<span className="inline-flex items-center gap-1.5 rounded-full bg-sky-100 px-2 py-0.5 text-xs font-medium text-sky-900">{statusLabel(column.status)}</span>'
        : "<StatusPill>{statusLabel(column.status)}</StatusPill>";
      built.files[board] =
        `${imports(built.table, board, others)}` +
        'import { CollapsedColumn } from "./CollapsedColumn";\n' +
        'import { statusLabel } from "./board-model";\n' +
        (own ? "" : 'import { StatusPill } from "../../components/list/status";\n') +
        `export const ColumnHead = ({ column }) => <header>${head}<CollapsedColumn/></header>;\n`;
      const result = await census(treeOf(built));
      if (own) {
        expect(result.code, result.output).toBe(1);
        expect(
          result.hits.filter((hit) => hit.startsWith(`hit ${board}`) && hit.includes("status")),
          result.output
        ).not.toEqual([]);
      } else {
        expect(result.hits).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

const cases: {
  name: string;
  file?: string;
  source: string;
  hits?: string[];
  /** Words the census prints for the row. */
  outputHas?: string;
  /** Words no hit of the row holds. */
  noHit?: string;
}[] = [
  {
    name: "canonical helpers are allowed and their consumers are listed",
    source:
      'import {statusGlyph, statusGlyphElement, MOVING_STATUSES} from "../../components/list/status-glyph"; import {relativeTimeLabel} from "../../components/list/relative-time"; void [statusGlyph, statusGlyphElement, MOVING_STATUSES, relativeTimeLabel];',
    outputHas: "consumer features/consumer/PrivateProbe.tsx takes status:",
  },
  {
    name: "aliased raw drawing tokens outside their owner fail",
    source:
      'import {priorityBadge as tone} from "../../theme/classes"; export const Renamed = () => <span className={tone[1]}/>;',
    hits: ["outside-the-set priority"],
  },
  {
    name: "durationText is not an age mark",
    source:
      'import {durationText} from "@legion/contracts/elapsed-text"; export const duration = durationText(100);',
  },
  {
    name: "canonical compact words in an Inbox row still fail",
    file: "features/inbox/TextRow.tsx",
    source:
      'import {compactAgeWords as words} from "../../components/list/relative-time"; export const Row = () => <span>{words(at)}</span>;',
    hits: ["view-draws-age-words age"],
  },
  {
    name: "the migrated editor labels group is a use of the set",
    file: "features/issue/IssueLabels.tsx",
    source:
      'import {EditorLabels} from "../../components/list/labels"; export const IssueLabels = ({page}) => page === null ? <EditorLabels chip="default"/> : <EditorLabels chip="details"/>;',
  },
  {
    name: "a map of canonical header chips and its measurement selector are no hit",
    source:
      'import {HeaderLabelChip as Chip} from "../../components/list/labels"; const selector = "[data-header-label]"; export const Header = ({labels}) => labels.slice(0, 2).map(label => <Chip key={label} label={label}/>);',
  },
  {
    name: "the canonical Details chip variant is a use of the set",
    source:
      'import {IssueLabels} from "../issue/IssueLabels"; export const Details = () => <IssueLabels chip="details" variant="rail"/>;',
  },
  {
    name: "a private labels chip map fails",
    source:
      "export const Chips = ({issue}) => (issue.labels ?? []).filter(Boolean).concat([]).slice(0, 2).map(label => <span key={label}>{label}</span>);",
    hits: ["outside-the-set labels"],
  },
  {
    name: "a labels map that returns objects is no hit",
    source: "export const active = labels.map(label => ({key: label, text: label}));",
  },
  {
    name: "a private capped labels group fails",
    source:
      'import {CappedGroup as Cap} from "../../components/CappedGroup"; export const Chips = () => <Cap name="labels"/>;',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a private data-header-label chip fails",
    source: 'export const Chip = () => <span data-header-label=""/>;',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a chip shape passed from a feature fails",
    source:
      'import {IssueLabels} from "../issue/IssueLabels"; export const Details = () => <IssueLabels chipClassName="rounded"/>;',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a className passed to a labels part other than LabelsGroup fails",
    source:
      'import {HeaderLabelChip} from "../../components/list/labels"; export const Chip = () => <HeaderLabelChip className="rounded"/>;',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a restored chipClassName prop fails",
    source: "export interface Props { chipClassName?: string }",
    hits: ["outside-the-set labels"],
  },
  {
    name: "a callback that mixes a canonical chip with private label markup fails",
    source:
      'import {HeaderLabelChip} from "../../components/list/labels"; export const Header = ({labels}) => labels.map(label => <><HeaderLabelChip label={label}/><span>{label}</span></>);',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a canonical labels import does not excuse private label markup elsewhere in the file",
    source:
      'import {LabelsGroup} from "../../components/list/labels"; export const Good = () => <LabelsGroup/>; export const Bad = ({labels}) => labels.map(label => <span>{label}</span>);',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a part marker outside its canonical definition fails",
    source: 'export const Copy = () => <span data-list-part="status" data-list-form="pill"/>;',
    hits: ["marker-outside-part status"],
  },
  {
    name: "a part marker written as an object-literal key fails",
    source: 'export const stamps = {"data-list-part": "urgency", "data-list-form": "accent"};',
    hits: ["marker-outside-part urgency"],
  },
  {
    name: "a spread of urgencyMarks is no hit",
    source:
      'import {urgencyMarks} from "../../components/list/urgency-words"; export const Frame = () => <article {...urgencyMarks("accent")}/>;',
  },
  {
    name: "urgencyAccent and urgencyTint consumers pass",
    file: "features/doc/typed-block-drawing.ts",
    source:
      'import {urgencyAccent, urgencyTint, urgencyMarks} from "../../components/list/urgency-words"; export const frame = u => ({class: urgencyAccent(u, "main") + urgencyTint(u), stamps: {...urgencyMarks("accent")}});',
  },
  {
    name: "an aliased askUrgencyAccent outside the urgency part fails",
    source:
      'import {askUrgencyAccent as accent} from "../../theme/classes"; export const Renamed = () => <article className={accent.high}/>;',
    hits: ["outside-the-set urgency"],
  },
  {
    name: "a private askBlockTint use fails",
    source:
      'import * as tones from "../../theme/classes"; export const tint = tones.askBlockTint.high;',
    hits: ["outside-the-set urgency"],
  },
  {
    name: "a private urgency map declared outside the urgency part fails",
    source:
      'const PAGE_URGENCY_ACCENT = {high: "border-red"}; export const colour = PAGE_URGENCY_ACCENT.high;',
    hits: ["second-definition urgency", "outside-the-set urgency"],
  },
  {
    name: "the Inbox list section drawn by ListFrame with the Inbox's className is no hit",
    file: "features/inbox/PrivateProbe.tsx",
    source: `import {ListFrame} from "../../components/list/ListFrame"; export const Frame = () => <ListFrame box={${INBOX_FRAME_BOX}}/>;`,
  },
  {
    name: "a frame-window name declared outside ListFrame.tsx fails",
    source: "export function useFrameWindow() { return null; }",
    hits: ["second-definition list-frame"],
  },
  {
    name: "a part's name declared as an interface or type outside its part fails",
    source: "export interface FrameWindow { rows: number } export type ControlRowProps = {};",
    hits: ["second-definition list-frame", "second-definition controls"],
  },
  {
    name: "fault (a): the board's raw column head status pill fails",
    file: "features/project/IssueBoard.tsx",
    source: `import {statusPill} from "../../theme/classes"; export const Head = () => <span className={\`\${statusPill.bg} \${statusPill.text} rounded-full px-2 py-1\`}>{statusLabel(column.status)}</span>;`,
    hits: ["outside-the-set status"],
  },
  {
    name: "fault (a) variant: a local StatusPill fails",
    file: "features/project/IssueBoard.tsx",
    source: "function StatusPill() {return <span/>;}",
    hits: ["second-definition status"],
  },
  {
    name: "fault (b): a private Inbox scroll frame and anchor fail",
    file: "features/inbox/PrivateProbe.tsx",
    source:
      'import {ViewportAnchor as Anchor} from "../shell/ViewportAnchor"; export const Frame = () => <section className="overflow-y-auto"><Anchor><ul/></Anchor></section>;',
    hits: ["view-draws-frame list-frame", "outside-the-set list-frame"],
    noHit: "view-misses-part list-frame",
  },
  {
    name: "fault (b) variant: a raw virtualizer fails",
    source:
      'import {useVirtualizer as windowRows} from "@tanstack/react-virtual"; export const windowed = windowRows({count: 1});',
    hits: ["outside-the-set list-frame"],
  },
  {
    name: "fault (c): the Issues tab's own search input fails",
    file: "features/project/issues-table-page.tsx",
    source: 'export const Filter = () => <input aria-label="Filter issues" type="search"/>;',
    hits: ["view-draws-control controls"],
  },
  {
    name: "fault (d): a second PriorityTag and raw priority badge fail",
    file: "components/PriorityTag.tsx",
    source:
      'import {priorityBadge} from "../theme/classes"; export function PriorityTag({level}) {return <span className={priorityBadge[level]}/>;}',
    hits: ["second-definition priority", "outside-the-set priority"],
  },
  {
    name: "fault (e): a restored formatAskAge fails",
    file: "features/inbox/ask-age.ts",
    source:
      'import {ageText} from "@legion/contracts/elapsed-text"; export function formatAskAge(at) {return ageText(Date.now() - at, "short");}',
    hits: ["second-definition age", "outside-the-set age"],
  },
  {
    name: "fault (f): a private ShortRowFrame in Inbox fails",
    file: "features/inbox/Inbox.tsx",
    source: "function ShortRowFrame() {return <article/>;}",
    hits: ["second-definition inbox-row-frame"],
  },
  {
    name: "a wrapper of a set part is no hit",
    source:
      'import {PriorityTag as Tag} from "../../components/list/priority"; export const LocalPriority = props => <Tag {...props}/>;',
  },
  {
    name: "a namespace raw status import fails",
    source:
      'import * as theme from "../../theme/classes"; export const Wrong = theme.statusPillDot;',
    hits: ["outside-the-set status"],
  },
  {
    name: "a require destructuring alias resolves its source",
    source:
      'const {priorityBadge: tone} = require("../../theme/classes"); export const Wrong = tone[1];',
    hits: ["outside-the-set priority"],
  },
  {
    name: "an import-equals raw binding resolves its source",
    source:
      'import theme = require("../../theme/classes"); export const Wrong = theme.priorityBadge[1];',
    hits: ["outside-the-set priority"],
  },
  {
    name: "a dynamic import raw binding resolves its source",
    source:
      'const theme = await import("../../theme/classes"); export const Wrong = theme["priorityBadge"][1];',
    hits: ["outside-the-set priority"],
  },
  {
    name: "an unrelated local spelling is no raw signal",
    source: 'const priorityBadge = "plain data"; export const datum = priorityBadge;',
  },
  {
    name: "a raw import does not capture a shadowing parameter",
    source:
      'import * as theme from "../../theme/classes"; export function datum(theme) {return theme.priorityBadge;}',
  },
  {
    name: "an intrinsic time outside the age part fails",
    source: "export const Wrong = () => <time dateTime={at}>{at}</time>;",
    hits: ["outside-the-set age"],
  },
  {
    name: "a claim actor drawn through AgentName fails",
    source:
      'import {AgentName as Name} from "../refs/AgentName"; export const Wrong = () => <Name actor={child.claim.actor}/>;',
    hits: ["outside-the-set holder"],
  },
  {
    name: "claim liveness data is no holder drawing",
    source: "export const holding = claim => claim.actor && claim.live;",
  },
  {
    name: "a status member that draws status words in an intrinsic element fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{statusLabel(status)}</span>;',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "a status member's status words inside StatusPill or in an attribute are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <section aria-label={statusLabel(status)}><StatusPill>{statusLabel(status)}</StatusPill></section>;',
  },
  {
    name: "a status member's status words in a native select's option are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Pick = ({statuses}) => <select>{statuses.map(status => <option key={status} value={status}>{statusLabel(status)}</option>)}</select>;',
  },
  {
    name: "status words drawn through an aliased statusLabel import fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel as words} from "../project/board-model"; export const Head = ({status}) => <b>{words(status)}</b>;',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <b>",
  },
  {
    name: "status words drawn through a namespace import inside a fragment fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import * as model from "../project/board-model"; export const Item = ({status, count}) => <li><>{model.statusText(status)} {count}</></li>;',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <li>",
  },
  {
    name: "status words drawn by a view file that is no status member are no hit",
    file: "features/project/issues-table-page.tsx",
    source:
      'import {statusLabel} from "./board-model"; export const Counts = ({status, count}) => <span>{statusLabel(status)} {count}</span>;',
  },
  {
    name: "a status member that binds status words to a const and draws it in an intrinsic element fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = statusLabel(status); return <span className="rounded-full">{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  ...[
    ["let", "let label = statusLabel(status);"],
    ["a later assignment", "let label: string; label = statusLabel(status);"],
    ["an object pattern", "const {label} = {count: 1, label: statusLabel(status)};"],
    ["an array pattern", "const [label] = [statusLabel(status)];"],
    ["a parenthesised initializer", "const label = (statusLabel(status) as string);"],
    ["a name bound to another", "const words = statusLabel(status); const label = words;"],
  ].map(([form, binding]) => ({
    name: `status words bound through ${form} and drawn in an intrinsic element fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; export function Head({status}) { ${binding} return <span>{label}</span>; }`,
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  })),
  {
    name: "a status member's const inside a block-bodied map callback drawn in an intrinsic element fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const List = ({statuses}) => <ul>{statuses.map((status) => { const label = statusLabel(status); return <li key={status}>{label}</li>; })}</ul>;',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <li>",
  },
  {
    name: "a status member's bound status words passed to a status mark or an attribute are no hit",
    file: "features/consumer/Consumer.tsx",
    source: `import {StatusRail} from "../../components/list/status"; import {statusLabel} from "../project/board-model"; export function Rail({status}) { const label = statusLabel(status); const {count} = {count: 2, label}; const pill = <StatusPill>{label}</StatusPill>; return <section aria-label={\`\${label} (collapsed)\`}><StatusRail>{label}</StatusRail><span>{pill}</span><span>{count}</span></section>; }`,
  },
  {
    name: "a LabelPill labels map resolves aliases",
    source:
      'import {LabelPill as Pill} from "../../components/Pill"; export const Wrong = ({labels}) => labels.map(label => <Pill>{label}</Pill>);',
    hits: ["outside-the-set labels"],
  },
  {
    name: "a block callback returning private labels JSX fails",
    source:
      "export const Wrong = ({labels}) => labels.map(label => {const value = label.trim(); return <span>{value}</span>;});",
    hits: ["outside-the-set labels"],
  },
  {
    name: "LabelsGroup keeps its group layout className",
    source:
      'import {LabelsGroup} from "../../components/list/labels"; export const Good = () => <LabelsGroup className="flex"/>;',
  },
  {
    name: "a controls view checkbox is no control hit",
    file: "features/project/issues-table-page.tsx",
    source: 'export const Pick = () => <input type="checkbox"/>;',
  },
  ...["select", "combobox", "listbox", "searchbox", "menu"].map((role) => ({
    name: `view-draws-control refuses ${role}`,
    file: "features/inbox/PrivateProbe.tsx",
    source: `export const Wrong = () => ${role === "select" ? "<select/>" : `<Picker role="${role}"/>`};`,
    hits: ["view-draws-control controls"],
  })),
  ...["relativeTimeLabel", "ageWords"].map((name) => ({
    name: `view-draws-age-words resolves ${name}`,
    file: "features/inbox/PrivateProbe.tsx",
    source: `import * as age from "../../components/list/relative-time"; export const Wrong = () => <span>{age.${name}(at)}</span>;`,
    hits: ["view-draws-age-words age"],
  })),
  ...["StatusGlyph", "status-glyph"].map((module) => ({
    name: `the legacy ${module} module fails`,
    source: `import old from "../../components/${module}"; void old;`,
    hits: ["outside-the-set status"],
  })),
  {
    name: "a legacy relative-time module fails",
    source: 'import {relativeTimeLabel as words} from "../refs/relative-time"; void words;',
    hits: ["outside-the-set age"],
  },
  {
    name: "an enum part name outside its files fails",
    source: "export enum StatusPill {wrong}",
    hits: ["second-definition status"],
  },
  {
    name: "a class part name outside its files fails",
    source: "export class PriorityTag {}",
    hits: ["second-definition priority"],
  },
  {
    name: "a direct dynamic-import drawing resolves its source",
    source: 'export const wrong = (await import("../../theme/classes")).priorityBadge[1];',
    hits: ["outside-the-set priority"],
  },
  {
    name: "a destructured variable still declares a part name",
    source: "const {wrong: PriorityTag} = values;",
    hits: ["second-definition priority"],
  },
  {
    name: "a primitive copy of a field overwritten with status words is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; let copied = box.text; copied = statusLabel(status); return <span>{box.text}</span>; }',
  },
  {
    name: "status words a discarded string replace returns are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = "plain"; label.replace("x", statusLabel(status)); return <span>{label}</span>; }',
  },
  {
    name: "status words written to a field through an object alias fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; const alias = box; alias.text = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words written to a field of a drawn local fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; box["text"] = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words a shorthand default of a destructuring assignment writes fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, source}) { let label; ({label = statusLabel(status)} = source); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words a shorthand property of a drawn object holds fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = statusLabel(status); const box = {label}; return <span>{box.label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words written into an object a shorthand destructuring assignment aliases fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {alias: {text: "plain"}}; let alias; ({alias} = box); alias.text = statusLabel(status); return <span>{box.alias.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words a for-of declaration iterates fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { for (const label of [statusLabel(status)]) return <span>{label}</span>; return null; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words a parameter's default holds fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, label = statusLabel(status)}) { return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words written to another field of an object holding a drawn string are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = "plain"; const box = {text: label}; box.other = statusLabel(status); return <span>{label}</span>; }',
  },
  {
    name: "status words written to another field of an object holding a drawn object are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const inner = {text: "plain"}; const box = {inner}; box.other = statusLabel(status); return <span>{inner.text}</span>; }',
  },
  {
    name: "status words written inside a drawn object through an object holding it fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const inner = {text: "plain"}; const box = {inner}; box.inner.text = statusLabel(status); return <span>{inner.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words written to a field through a parameter default alias fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; function change(alias = box) { alias.text = statusLabel(status); } change(); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words written to a field through a for-of alias fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; for (const alias of [box]) alias.text = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  // A status member's own drawing of status words through code the census follows: a
  // block-bodied useMemo, a function of its file that returns them, a state setter or
  // Object.assign into a drawn object. Each draws the words in an intrinsic element.
  ...[
    [
      "a block-bodied useMemo",
      'import {useMemo} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = useMemo(() => { return statusLabel(status); }, [status]); return <span>{label}</span>; }',
    ],
    [
      "a block-bodied arrow function",
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = () => { return statusLabel(status); }; return <span>{label()}</span>; }',
    ],
    [
      "a function declared in the component",
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { function label() { return statusLabel(status); } return <span>{label()}</span>; }',
    ],
    [
      "a helper of the module",
      'import {statusLabel} from "../project/board-model"; function label(status) { return statusLabel(status); } export function Head({status}) { return <span>{label(status)}</span>; }',
    ],
    [
      "a state setter",
      'import {useEffect, useState} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [label, setLabel] = useState(""); useEffect(() => { setLabel(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
    ],
    [
      "Object.assign into a drawn object",
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: ""}; Object.assign(box, {text: statusLabel(status)}); return <span>{box.text}</span>; }',
    ],
  ].map(([form, source]) => ({
    name: `status words a status member draws through ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source,
    hits: ["outside-the-set status"],
  })),
  // A status member's own pill or text drawn by a shared component outside the status set.
  ...[
    [
      "the children of a generic Pill",
      'import {Pill} from "../../components/Pill"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <Pill>{statusLabel(status)}</Pill>;',
    ],
    [
      "the text of a TruncatedText",
      'import {TruncatedText} from "../../components/TruncatedText"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <TruncatedText children={statusLabel(status)} />;',
    ],
  ].map(([form, source]) => ({
    name: `status words a status member draws as ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source,
    hits: ["outside-the-set status"],
  })),
  // A reducer's dispatch writes the state the member draws, as a useState setter does.
  {
    name: "status words a status member draws through a useReducer dispatch fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect, useReducer} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [label, send] = useReducer((_, next) => next, ""); useEffect(() => { send(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
  },
  // Status words in dangerouslySetInnerHTML's __html reach displayed content.
  {
    name: "status words a status member draws through dangerouslySetInnerHTML fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <div dangerouslySetInnerHTML={{__html: statusLabel(status)}} />;',
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <div dangerouslySetInnerHTML>",
  },
  // What the status words rule accepts, and the transfers it cannot read, which it names.
  {
    name: "a status member's status words in a TruncatedText inside StatusPill are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {TruncatedText} from "../../components/TruncatedText"; import {statusLabel} from "../project/board-model"; export const status = { cell: ({ getValue }) => { const label = statusLabel(getValue<IssueStatus>()); return (<span className="flex min-w-0 [&>span]:min-w-0 [&>span]:max-w-full"><StatusPill><TruncatedText className="min-w-0" title={label}>{label}</TruncatedText></StatusPill></span>); } };',
  },
  {
    name: "a status member's choice-label callbacks handed to MultiSelect are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useCallback} from "react"; import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; export function Pick({statuses}) { const labelOf = (status) => statusText(status); const byCallback = useCallback((status) => statusText(status), []); return <><MultiSelect optionLabel={statusText} options={statuses}/><MultiSelect optionLabel={(status) => statusText(status)} options={statuses}/><MultiSelect optionLabel={labelOf} options={statuses}/><MultiSelect optionLabel={byCallback} options={statuses}/></>; }',
  },
  {
    name: "status words a block-bodied useMemo computes but does not return are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useMemo} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const tone = useMemo(() => { const words = statusLabel(status); console.info(words); return "neutral"; }, [status]); return <span>{tone}</span>; }',
  },
  {
    name: "status words a block handed to a call the census does not follow fail as an unread transfer",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useWords} from "../shared/words"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = useWords(() => { return statusLabel(status); }); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of useWords",
  },
  {
    name: "status words handed with a drawn object to a call the census does not follow fail as an unread transfer",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: ""}; record(box, statusLabel(status)); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
  },
  {
    name: "status words a block-bodied map callback computes and draws inside StatusPill are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusText} from "../project/board-model"; export const List = ({children}) => <ul>{children.map((child) => { const words = statusText(child.status); return <li key={child.key}><StatusPill>{words}</StatusPill></li>; })}</ul>;',
  },
  {
    name: "status words a named function handed to a call the census does not follow fail as an unread transfer",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({statuses}) { const words = (status) => statusLabel(status); return <span>{statuses.map(words)}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of statuses.map",
  },
  {
    name: "status words reach private span through an array-held formatter fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const labels = [statusLabel]; return <span>{labels[0](status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through a comma-wrapped formatter fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{(Date.now(), statusLabel)(status)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through a direct formatter callback fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({statuses}) => <span>{statuses.map(statusLabel)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through spread children fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span {...{children: statusLabel(status)}} />;',
    hits: ["outside-the-set status"],
  },
  {
    name: "bounded status transfer through an array-held local wrapper fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const labels = [(s: IssueStatus) => statusLabel(s)]; return <span>{labels[0](status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "bounded status transfer through a selected local callback fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({statuses}: {statuses: IssueStatus[]}) { const labels = [(s: IssueStatus) => statusLabel(s)]; return <span>{statuses.map(labels[0])}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "bounded status transfer through a literal argument spread fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export const Head = ({statuses}: {statuses: IssueStatus[]}) => <span>{statuses.map(...[statusLabel] as const)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "bounded status transfer through a selected HTML payload fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {html: {__html: statusLabel(status)}}; return <div dangerouslySetInnerHTML={box.html} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "bounded status transfer ignores an unrelated field write",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text: string; other?: string} = {text: "plain"}; box.other = statusLabel(status); return <span>{box.text}</span>; }',
  },
  {
    name: "status transfer through a callable returned by a same-file function fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function wordsOf(): (status: IssueStatus) => string { return statusLabel; } export function Head({status}: {status: IssueStatus}) { return <span>{wordsOf()(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a source function handed to a same-file higher-order function fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const apply = (f: (s: IssueStatus) => string) => f(status); return <span>{apply(statusLabel)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an object-literal getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { get text(): string { return statusLabel(status); } }; return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a named-object children spread fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {children: statusLabel(status)}; return <span {...props} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a named-object HTML payload spread fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {dangerouslySetInnerHTML: {__html: statusLabel(status)}}; return <div {...props} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a named-object spread of status words as title metadata passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {title: statusLabel(status)}; return <span {...props}>plain</span>; }',
  },
  {
    name: "a named-object children spread on a native option passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {children: statusLabel(status)}; return <select><option {...props} /></select>; }',
  },
  {
    name: "status transfer through a same-file arrow a same-file function returns fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function make() { return (s: IssueStatus) => statusLabel(s); } export function Head({status}: {status: IssueStatus}) { return <span>{make()(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a words-returning callback handed to a same-file function fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const apply = (f: () => string) => f(); const words = () => statusLabel(status); return <span>{apply(words)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain callback handed to a same-file function passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const apply = (f: () => string) => f(); return <span>{apply(() => "plain")}</span>; }',
  },
  {
    name: "status transfer through an object-literal method fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { text(): string { return statusLabel(status); } }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain object-literal getter beside a status field passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { get text(): string { return "plain"; }, other: statusLabel(status) }; return <span>{box.text}</span>; }',
  },
  {
    name: "status transfer through a source function handed inside an object argument fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const apply = ({f}: {f: (s: IssueStatus) => string}) => f(status); return <span>{apply({f: statusLabel})}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { status: IssueStatus; constructor(status: IssueStatus) { this.status = status; } get text(): string { return statusLabel(this.status); } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an Object.defineProperty getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text?: string} = {}; Object.defineProperty(box, "text", {get: () => statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain object-literal method beside a status field passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { other: statusLabel(status), text(): string { return "plain"; } }; return <span>{box.text()}</span>; }',
  },
  {
    name: "status transfer through a method of a nested object field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {inner: {text(): string { return statusLabel(status); }}}; return <span>{box.inner.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method of an object written elsewhere fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text(): string; other?: number} = { text(): string { return statusLabel(status); } }; box.other = 1; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method of a same-file call's result fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { function make() { return { text(): string { return statusLabel(status); } }; } return <span>{make().text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {raw: statusLabel(status), get text(): string { return this.raw; }}; return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter of a whole displayed object fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { get text(): string { return statusLabel(status); } }; return <span>{JSON.stringify(box)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a getter overriding an earlier spread status field passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {...{text: statusLabel(status)}, get text(): string { return "plain"; }}; return <span>{box.text}</span>; }',
  },
  {
    name: "a setter overriding an earlier spread status field passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {...{text: statusLabel(status)}, set text(v: string) {}}; return <span>{String(box.text)}</span>; }',
  },
  {
    name: "a method's parameter default in a whole displayed object passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { fmt(v: string = statusLabel(status)): string { return "plain"; } }; return <span>{JSON.stringify(box)}</span>; }',
  },
  {
    name: "explicit children beside a named-object children spread pass",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {children: statusLabel(status)}; return <span {...props}>plain</span>; }',
  },
  {
    name: "status words handed to a call beside an object around a drawn object fail as an unread transfer",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: ""}; record({box}, statusLabel(status)); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
  },
  {
    name: "status words a block-bodied useMemo returns are read as a drawing, not as an unread call",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useMemo} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = useMemo(() => { return statusLabel(status); }, [status]); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
    noHit: "unread",
  },
  {
    name: "status words Object.assign writes into a drawn object are read as a drawing, not as an unread call",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: ""}; Object.assign(box, {text: statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
    noHit: "unread",
  },
  {
    // The fixture's header takes the file's first two lines, so the second line here is line 4.
    name: "status words two functions of the file return through each other fail on each line that draws them",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; function a(s) { return s ? b(s) : statusLabel(s); } function b(s) { return a(s); } export const First = ({x}) => <span>{a(x)}</span>;\nexport const Second = ({x}) => <span>{b(x)}</span>;',
    hits: ["outside-the-set status"],
    outputHas: "Consumer.tsx:4: outside-the-set status: status words drawn in <span>",
  },
  {
    name: "status words handed to a custom hook's updater fail as an unread transfer",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect} from "react"; import {useLabel} from "../shared/useLabel"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [label, update] = useLabel(); useEffect(() => { update(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of update",
  },
  {
    name: "status words handed to a member of a call result reach an alias of its drawn value",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect} from "react"; import {useBox} from "../shared/useBox"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = useBox(); const shown = box.value; useEffect(() => { box.set(statusLabel(status)); }, [status]); return <span>{shown}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of box.set",
  },
  {
    name: "a reducer's dispatch handed only a literal does not transfer status words",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect, useReducer} from "react"; export function Head({status}) { const [label, send] = useReducer((_, next) => next, ""); useEffect(() => { send("plain"); }, [status]); return <span>{label}</span>; }',
  },
  {
    name: "literal dangerouslySetInnerHTML beside status words in an intrinsic aria-label is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <div dangerouslySetInnerHTML={{__html: "plain"}} aria-label={statusLabel(status)} />;',
  },
  // A function from the same call result, found through aliases, destructurings, field reads,
  // wrappers and nested members of the result.
  ...[
    [
      "an alias of a hook's updater",
      'import {useLabel} from "../shared/useLabel"; export function Head({status}) { const [label, update] = useLabel(); const send = update; useEffect(() => { send(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
      "send",
    ],
    [
      "separately selected fields of a hook's tuple",
      'import {useLabel} from "../shared/useLabel"; export function Head({status}) { const pair = useLabel(); const label = pair[0]; const send = pair[1]; useEffect(() => { send(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
      "send",
    ],
    [
      "a destructuring of a name holding a hook's result",
      'import {useStore} from "../shared/useStore"; export function Head({status}) { const store = useStore(); const {value, set} = store; useEffect(() => { set(statusLabel(status)); }, [status]); return <span>{value}</span>; }',
      "set",
    ],
    [
      "a destructuring of a hook's result drawn by its own field",
      'import {useBox} from "../shared/useBox"; export function Head({status}) { const box = useBox(); const {set} = box; useEffect(() => { set(statusLabel(status)); }, [status]); return <span>{box.value}</span>; }',
      "set",
    ],
    [
      "an alias of a hook's result calling a member",
      'import {useBox} from "../shared/useBox"; export function Head({status}) { const box = useBox(); const shown = box.value; const other = box; useEffect(() => { other.set(statusLabel(status)); }, [status]); return <span>{shown}</span>; }',
      "other.set",
    ],
    [
      "a member called through a non-null assertion",
      'import {useBox} from "../shared/useBox"; export function Head({status}) { const box = useBox(); const shown = box.value; useEffect(() => { box!.set(statusLabel(status)); }, [status]); return <span>{shown}</span>; }',
      "box!.set",
    ],
    [
      "a member called through a type assertion",
      'import {useBox} from "../shared/useBox"; export function Head({status}) { const box = useBox(); const shown = box.value; useEffect(() => { (box as Box).set(statusLabel(status)); }, [status]); return <span>{shown}</span>; }',
      "(box as Box).set",
    ],
    [
      "a nested member",
      'import {useBox} from "../shared/useBox"; export function Head({status}) { const box = useBox(); const shown = box.value; useEffect(() => { box.api.set(statusLabel(status)); }, [status]); return <span>{shown}</span>; }',
      "box.api.set",
    ],
    [
      "a sibling's member beside a nested pattern",
      'import {useStore} from "../shared/useStore"; export function Head({status}) { const {state: {label}, actions} = useStore(); useEffect(() => { actions.set(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
      "actions.set",
    ],
    [
      "a computed member",
      'import {useBox} from "../shared/useBox"; export function Head({status, key}) { const box = useBox(); const shown = box.value; useEffect(() => { box[key](statusLabel(status)); }, [status, key]); return <span>{shown}</span>; }',
      "box[key]",
    ],
    [
      "a pattern over a name holding a reducer's result",
      'import {useReducer} from "react"; export function Head({status}) { const result = useReducer((_, next) => next, ""); const [label, send] = result; useEffect(() => { send(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
      "send",
    ],
  ].map(([form, source, callee]) => ({
    name: `status words handed to ${form} fail as an unread transfer`,
    file: "features/consumer/Consumer.tsx",
    source: `import {useEffect} from "react"; import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
    outputHas: `through an unread call of ${callee}`,
  })),
  // Only the __html of dangerouslySetInnerHTML is rendered.
  ...[
    [
      "a whole dangerouslySetInnerHTML payload",
      "export function Head({status}) { const html = {__html: statusLabel(status)}; return <div dangerouslySetInnerHTML={html} />; }",
    ],
    [
      "a dangerouslySetInnerHTML set by a spread written in place",
      "export const Head = ({status}) => <div {...{dangerouslySetInnerHTML: {__html: statusLabel(status)}}} />;",
    ],
    [
      "a dangerouslySetInnerHTML __html reached through a function",
      'export const Head = ({statuses}) => <div dangerouslySetInnerHTML={{__html: statuses.map((status) => statusLabel(status)).join(", ")}} />;',
    ],
  ].map(([form, source]) => ({
    name: `status words in ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <div dangerouslySetInnerHTML>",
  })),
  {
    name: "status words only in a dangerouslySetInnerHTML payload's other properties are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const html = {__html: "plain", metadata: statusLabel(status)}; return <><div dangerouslySetInnerHTML={html} /><div dangerouslySetInnerHTML={{__html: "plain", metadata: statusLabel(status)}} /></>; }',
  },
  {
    name: "a reducer's dispatch handed a value that carries no status words is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect, useReducer} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [label, send] = useReducer((_, next) => next, ""); useEffect(() => { send(status); }, [status]); return <span aria-label={statusLabel(status)}>{label}</span>; }',
  },
  {
    name: "a comparison of status words in a sibling's call is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useIssue} from "../shared/useIssue"; import {statusLabel} from "../project/board-model"; export function Head({query}) { const {issue, statuses} = useIssue(); const known = statuses.some((s) => statusLabel(s) === query); return <span>{issue.title}</span>; }',
  },
  {
    name: "status words handed to one call's result do not reach another call's drawn result",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect} from "react"; import {useBox} from "../shared/useBox"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const first = useBox(); const second = useBox(); useEffect(() => { first.set(statusLabel(status)); }, [status]); return <span>{second.value}</span>; }',
  },
  {
    name: "status words a useState setter writes are read as a drawing, not as an unread call",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect, useState} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [label, setLabel] = useState(""); useEffect(() => { setLabel(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
    noHit: "unread",
  },
  {
    name: "status words compared inside an intrinsic element's text are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status, query}) => <span>{statusLabel(status) === query ? "match" : "other"}</span>;',
  },
  {
    name: "an array-held formatter that is no status word function is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; export function Head({status}) { const labels = [plainLabel]; return <span>{labels[0](status)}</span>; }',
  },
  {
    name: "a comma-wrapped formatter whose last operand is no status word function is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{(Date.now(), statusLabel, plainLabel)(status)}</span>;',
  },
  {
    name: "an unrelated formatter callback in a private span is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; export const Head = ({statuses}) => <span>{statuses.map(plainLabel)}</span>;',
  },
  {
    name: "status words in an intrinsic element's spread title are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span {...{title: statusLabel(status)}} />;',
  },
  {
    name: "a status member's useCallback of statusLabel handed to MultiSelect is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useCallback} from "react"; import {MultiSelect} from "../../components/MultiSelect"; import {statusLabel} from "../project/board-model"; export function Pick({statuses}) { const labelOf = useCallback(statusLabel, []); return <MultiSelect optionLabel={labelOf} options={statuses}/>; }',
  },
  ...[
    [
      "a direct useCallback of statusLabel",
      'import {useCallback} from "react"; export const Head = ({status}) => <span>{useCallback(statusLabel, [])(status)}</span>;',
    ],
    [
      "a bound useCallback of statusLabel",
      'import {useCallback} from "react"; export function Head({status}) { const label = useCallback(statusLabel, []); return <span>{label(status)}</span>; }',
    ],
    [
      "an imported formatter's shorthand property",
      "export function Head({status}) { const fns = {statusLabel}; return <span>{fns.statusLabel(status)}</span>; }",
    ],
    [
      "an array's literal spread",
      "export const Head = ({status}) => <span>{[...[statusLabel]][0](status)}</span>;",
    ],
    [
      "an array spread of a bound literal",
      "export function Head({status}) { const source = [statusLabel]; const fns = [...source]; return <span>{fns[0](status)}</span>; }",
    ],
    [
      "an object's literal spread",
      "export const Head = ({status}) => <span>{({...{label: statusLabel}}).label(status)}</span>;",
    ],
    [
      "an object spread of a bound shorthand",
      "export function Head({status}) { const source = {statusLabel}; const fns = {...source}; return <span>{fns.statusLabel(status)}</span>; }",
    ],
    [
      "a formatter callback selected from a spread object",
      "export const Head = ({statuses}) => <span>{statuses.map(({...{statusLabel}}).statusLabel)}</span>;",
    ],
    [
      "a literal selection from a mixed array",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status}) => <span>{[statusLabel, plainLabel][0](status)}</span>;',
    ],
    [
      "a literal selection after an array spread",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status}) => <span>{[...[plainLabel], statusLabel][1](status)}</span>;',
    ],
    [
      "a nested field of a mixed literal container",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status}) => <span>{({fns: [plainLabel, statusLabel]}).fns[1](status)}</span>;',
    ],
    [
      "a dynamic selection from a mixed array",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status, index}) => <span>{[statusLabel, plainLabel][index](status)}</span>;',
    ],
    [
      "a dynamic selection from a mixed object",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status, key}) => <span>{({status: statusLabel, plain: plainLabel})[key](status)}</span>;',
    ],
    [
      "a conditional formatter reference",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status, useStatus}) => <span>{(useStatus ? statusLabel : plainLabel)(status)}</span>;',
    ],
    [
      "a logical formatter reference",
      'import {plainLabel} from "../shared/labels"; export const Head = ({status}) => <span>{(statusLabel ?? plainLabel)(status)}</span>;',
    ],
    [
      "an intrinsic children attribute",
      "export const Head = ({status}) => <span children={statusLabel(status)} />;",
    ],
  ].map(([form, source]) => ({
    name: `status words reach private span through ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
  })),
  ...[
    [
      "a literal selection of the plain formatter from a mixed array",
      "export const Head = ({status}) => <span>{[statusLabel, plainLabel][1](status)}</span>;",
    ],
    [
      "a string-index selection of the plain formatter from a mixed array",
      'export const Head = ({status}) => <span>{[statusLabel, plainLabel]["1"](status)}</span>;',
    ],
    [
      "a literal selection of the plain formatter from a mixed object",
      "export const Head = ({status}) => <span>{({status: statusLabel, plain: plainLabel}).plain(status)}</span>;",
    ],
    [
      "a bound mixed object's plain field",
      "export function Head({status}) { const fns = {status: statusLabel, plain: plainLabel}; return <span>{fns.plain(status)}</span>; }",
    ],
    [
      "a nested mixed container's plain formatter",
      "export const Head = ({status}) => <span>{({fns: [statusLabel, plainLabel]}).fns[1](status)}</span>;",
    ],
    [
      "a plain formatter after a literal array spread",
      "export const Head = ({status}) => <span>{[...[statusLabel], plainLabel][1](status)}</span>;",
    ],
    [
      "a plain formatter selected from a bound array spread",
      "export function Head({status}) { const source = [statusLabel, plainLabel]; const fns = [...source]; return <span>{fns[1](status)}</span>; }",
    ],
    [
      "a plain formatter selected from a literal object spread",
      "export const Head = ({status}) => <span>{({...{status: statusLabel, plain: plainLabel}}).plain(status)}</span>;",
    ],
    [
      "a plain formatter selected from a bound object spread",
      "export function Head({status}) { const source = {status: statusLabel, plain: plainLabel}; const fns = {...source}; return <span>{fns.plain(status)}</span>; }",
    ],
    [
      "a literal property overriding a spread formatter",
      "export function Head({status}) { const fns = {...{label: statusLabel}, label: plainLabel}; return <span>{fns.label(status)}</span>; }",
    ],
    [
      "a spread property overriding a literal formatter",
      "export const Head = ({status}) => <span>{({label: statusLabel, ...{label: plainLabel}}).label(status)}</span>;",
    ],
    [
      "an unrelated field written beside a selected plain formatter",
      "export function Head({status}) { const fns = {plain: plainLabel}; fns.other = statusLabel; return <span>{fns.plain(status)}</span>; }",
    ],
    [
      "a shadowing shorthand formatter",
      "export function Head({status, statusLabel}) { const fns = {statusLabel}; return <span>{fns.statusLabel(status)}</span>; }",
    ],
    [
      "a shadowing formatter in literal spreads",
      "export function Head({status, statusLabel}) { const fns = {...{statusLabel}}; return <span>{[...[fns.statusLabel]][0](status)}</span>; }",
    ],
    [
      "a direct useCallback of an unrelated formatter",
      'import {useCallback} from "react"; export const Head = ({status}) => <span>{useCallback(plainLabel, [])(status)}</span>;',
    ],
    [
      "a direct useCallback of a shadowing formatter",
      'import {useCallback} from "react"; export function Head({status, statusLabel}) { return <span>{useCallback(statusLabel, [])(status)}</span>; }',
    ],
    [
      "a plain formatter callback selected from a mixed array",
      "export const Head = ({statuses}) => <span>{statuses.map([statusLabel, plainLabel][1])}</span>;",
    ],
  ].map(([form, source]) => ({
    name: `${form} is no status word hit`,
    file: "features/consumer/Consumer.tsx",
    source: `import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; ${source}`,
  })),
  {
    name: "status words in a native option's spread children are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Pick = ({status}) => <select><option {...{children: statusLabel(status)}} /></select>;',
  },
  {
    name: "status words in spread children inside the canonical mark are no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <StatusPill><span {...{children: statusLabel(status)}} /></StatusPill>;',
  },
  {
    name: "a wrapped literal selector keeps the plain formatter's array position",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{[statusLabel, plainLabel][(1 as const)](status)}</span>;',
  },
  {
    name: "a wrapped literal selector keeps the plain formatter's object field",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{({status: statusLabel, plain: plainLabel})[("plain" as const)](status)}</span>;',
  },
  {
    name: "status words reach private span through an assigned formatter field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {label: plainLabel}; fns.label = statusLabel; return <span>{fns.label(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through Object.assign of a formatter field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {label: plainLabel}; Object.assign(fns, {label: statusLabel}); return <span>{fns.label(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  ...[
    [
      "an array pattern over a literal spread",
      "export function Head({status}) { const [label] = [...[statusLabel]]; return <span>{label(status)}</span>; }",
    ],
    [
      "an object pattern over a named literal",
      "export function Head({status}) { const fns = {label: statusLabel}; const {label} = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "an array pattern over a named literal spread",
      "export function Head({status}) { const source = [plainLabel, statusLabel]; const [, label] = [...source]; return <span>{label(status)}</span>; }",
    ],
    [
      "an object pattern over a named literal spread",
      "export function Head({status}) { const source = {label: statusLabel, plain: plainLabel}; const fns = {...source}; const {label} = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "a nested pattern through local literal aliases",
      "export function Head({status}) { const source = {nested: [plainLabel, statusLabel]}; const alias = source; const {nested: [, label]} = alias; return <span>{label(status)}</span>; }",
    ],
    [
      "a field-read alias before an array pattern",
      "export function Head({status}) { const source = {nested: [statusLabel, plainLabel]}; const fns = source.nested; const [label] = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "useCallback of a destructured formatter",
      'import {useCallback} from "react"; export function Head({status}) { const [label] = [...[statusLabel]]; const fn = useCallback(label, []); return <span>{fn(status)}</span>; }',
    ],
    [
      "a destructured formatter callback",
      "export function Head({statuses}) { const fns = {label: statusLabel}; const {label} = fns; return <span>{statuses.map(label)}</span>; }",
    ],
    [
      "a nested pattern through a self-referencing literal",
      "export function Head({status}) { const fns = {label: statusLabel}; fns.self = fns; const {self: {label}} = fns; return <span>{label(status)}</span>; }",
    ],
  ].map(([form, source]) => ({
    name: `status words reach private span through ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
  })),
  ...[
    [
      "an array pattern's plain formatter from a mixed literal spread",
      "export function Head({status}) { const [label] = [...[plainLabel, statusLabel]]; return <span>{label(status)}</span>; }",
    ],
    [
      "an array pattern's plain formatter from a named mixed spread",
      "export function Head({status}) { const source = [statusLabel, plainLabel]; const [, label] = [...source]; return <span>{label(status)}</span>; }",
    ],
    [
      "an object pattern's plain formatter from a named mixed literal",
      "export function Head({status}) { const fns = {status: statusLabel, label: plainLabel}; const {label} = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "an object pattern's plain override of a spread formatter",
      "export function Head({status}) { const source = {label: statusLabel}; const fns = {...source, label: plainLabel}; const {label} = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "a nested pattern's plain formatter through literal aliases",
      "export function Head({status}) { const source = {nested: [statusLabel, plainLabel]}; const alias = source; const {nested: [, label]} = alias; return <span>{label(status)}</span>; }",
    ],
    [
      "a field-read alias's destructured plain formatter",
      "export function Head({status}) { const source = {nested: [statusLabel, plainLabel]}; const fns = source.nested; const [, label] = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "a shadowing formatter destructured from a literal spread",
      "export function Head({status, statusLabel}) { const [label] = [...[statusLabel]]; return <span>{label(status)}</span>; }",
    ],
    [
      "a nested pattern's plain formatter through a self-reference",
      "export function Head({status}) { const fns = {status: statusLabel, label: plainLabel}; fns.self = fns; const {self: {label}} = fns; return <span>{label(status)}</span>; }",
    ],
    [
      "a named mixed object's destructured primitive",
      'export function Head({status}) { const source = {plain: "literal", words: statusLabel(status)}; const {plain} = source; return <span>{plain}</span>; }',
    ],
    [
      "a named object's destructured plain formatter beside an unrelated write",
      "export function Head({status}) { const fns = {label: plainLabel}; fns.other = statusLabel; const {label} = fns; return <span>{label(status)}</span>; }",
    ],
  ].map(([form, source]) => ({
    name: `${form} is no status word hit`,
    file: "features/consumer/Consumer.tsx",
    source: `import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; ${source}`,
  })),
  {
    name: "a deeper formatter write does not replace a destructured object's plain field",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const base = {sub: {plain: plainLabel}}; base.sub.words = statusLabel; const {sub} = base; return <span>{sub.plain(status)}</span>; }',
  },
  {
    name: "status words reach private span through a destructured object's written formatter fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const base = {sub: {plain: plainLabel}}; base.sub.words = statusLabel; const {sub} = base; return <span>{sub.words(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through an array rest formatter fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [, ...others] = [plainLabel, statusLabel]; return <span>{others[0](status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "an array rest spread preserves a plain nested formatter field",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [, ...others] = [null, {plain: plainLabel, words: statusLabel}]; const fns = [...others]; return <span>{fns[0].plain(status)}</span>; }',
  },
  {
    name: "status words reach private span through a self-referencing formatter field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {label: statusLabel}; fns.self = fns; return <span>{fns.self.label(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a self-referencing object's plain formatter field is no status word hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {plain: plainLabel, words: statusLabel}; fns.self = fns; return <span>{fns.self.plain(status)}</span>; }',
  },
  {
    name: "status words reach private span through a dynamic member selector fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status, props}) => <span>{[statusLabel, plainLabel][props.i](status)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through a computed formatter property fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, key}) { const fns = {[key]: statusLabel}; return <span>{fns.label(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "an array rest selection preserves a plain nested formatter field",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [, ...others] = [{plain: plainLabel, words: statusLabel}, {plain: plainLabel, words: statusLabel}]; return <span>{others[0].plain(status)}</span>; }',
  },
  {
    name: "status words reach private span through two self-referencing field reads fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {label: statusLabel}; fns.self = fns; return <span>{fns.self.self.label(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through an array rest spread formatter fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [, ...others] = [plainLabel, statusLabel]; const fns = [...others]; return <span>{fns[0](status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "bounded status transfer through a named tuple of selected local callbacks stays unread",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({statuses}: {statuses: IssueStatus[]}) { const callbacks = {label: (s: IssueStatus) => statusLabel(s)}; const args = [callbacks.label] as const; return <span>{statuses.map(...args)}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of statuses.map",
    noHit: "status words drawn",
  },
  {
    name: "bounded status transfer keeps a plain selected callback through a tuple spread",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({statuses}: {statuses: IssueStatus[]}) { const callbacks = [(s: IssueStatus) => statusLabel(s), (_s: IssueStatus) => "plain"] as const; const args = [callbacks[1]] as const; return <span>{statuses.map(...args)}</span>; }',
  },
  {
    name: "bounded status transfer keeps unread mutation of a nested displayed field",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; record(box.shown, statusLabel(status)); return <span>{box.shown.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
  },
  {
    name: "bounded status transfer ignores unread mutation of a sibling field",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; record(box.other, statusLabel(status)); return <span>{box.shown.text}</span>; }',
  },
  {
    name: "bounded status transfer selects only HTML content from a nested payload",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {html: {__html: "plain", metadata: statusLabel(status)}}; return <div dangerouslySetInnerHTML={box.html} />; }',
  },
  {
    name: "bounded status transfer projects an inline displayed field before carrying words",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export const Head = ({status}: {status: IssueStatus}) => <span>{({text: "plain", other: statusLabel(status)}).text}</span>;',
  },
  {
    name: "bounded status transfer reads only the last displayed comma operand",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export const Head = ({status}: {status: IssueStatus}) => <span>{(statusLabel(status), "plain")}</span>;',
  },
  {
    name: "bounded status transfer retains words in a selected array receiver",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {items: [statusLabel(status)]}; return <span>{box.items.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <span>",
  },
  {
    name: "bounded status transfer keeps unread mutation through a selected array receiver",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {items: ["plain"]}; record(box.items, statusLabel(status)); return <span>{box.items.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
  },
  {
    name: "bounded status transfer does not display a status-bearing computed index",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const key = statusLabel(status); const items: Record<string, string> = {plain: "plain"}; return <span>{items[key]}</span>; }',
  },
  ...[
    ["a generic component prop", "<Panel icon={<><>{statusLabel(status)}</></>} />"],
    ["an intrinsic children prop", "<span children={<>{statusLabel(status)}</>} />"],
  ].map(([form, drawing]) => ({
    name: `bounded status transfer draws words through fragments in ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; export const Head = ({status}) => ${drawing};`,
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in",
  })),
  {
    name: "bounded status transfer keeps fragment words inside native options and canonical marks",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <><select><option><>{statusLabel(status)}</></option></select><StatusPill><span><>{statusLabel(status)}</></span></StatusPill></>;',
  },
  ...[
    ["a logical choice", '<span>{box.text || "-"}</span>'],
    ["a conditional branch", '<span>{flag ? box.text : "-"}</span>'],
    ["a template interpolation", `<span>{\`\${box.text}\`}</span>`],
    ["an argument object", "<span>{fmt({text: box.text})}</span>"],
    ["a displayed array", "<span>{[box.text]}</span>"],
    ["a component prop object", "<Panel value={{text: box.text}} />"],
    ["a spread children prop", "<span {...{children: box.text}} />"],
    ["a projected inline field", "<span>{({text: box.text}).text}</span>"],
    ["a projected inline array entry", "<span>{[box.text][0]}</span>"],
  ].map(([form, drawing]) => ({
    name: `bounded status transfer keeps unread mutation through ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {record, fmt} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const box = {text: "plain"}; record(box, statusLabel(status)); return ${drawing}; }`,
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
    noHit: "status words drawn",
  })),
  {
    name: "bounded status transfer keeps a composite's unread sibling separate",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; record(box.other, statusLabel(status)); return <span>{box.shown.text || "-"}</span>; }',
  },
  {
    name: "bounded status transfer discards an unread inline projection's sibling",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; record(box, statusLabel(status)); return <span>{({text: "plain", other: box.text}).text}</span>; }',
  },
  {
    name: "bounded status transfer does not mutate a previously copied primitive",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; const copied = box.text; record(box, statusLabel(status)); return <span>{copied}</span>; }',
  },
  ...[
    ["a whole displayed field", "<span>{box.items}</span>"],
    ["a displayed method receiver", '<span>{box.items.join(", ")}</span>'],
  ].map(([form, drawing]) => ({
    name: `bounded status transfer includes deeper writes in ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {items: ["plain"]}; box.items[0] = statusLabel(status); return ${drawing}; }`,
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <span>",
    noHit: "unread",
  })),
  {
    name: "bounded status transfer keeps deeper callable writes out of a selected plain arrow",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const base = {sub: {plain: () => "plain"}}; base.sub.words = () => statusLabel(status); const {sub} = base; return <span>{sub.plain()}</span>; }',
  },
  ...[
    ["a shared local-arrow choice DAG", "const f0 = () => statusLabel(status);"],
    [
      "every callable leaf of a shared choice DAG",
      'const plain = () => "plain"; const words = () => statusLabel(status); const f0 = flag ? plain : words;',
    ],
  ].map(([form, start]) => ({
    name: `bounded status transfer follows ${form}`,
    file: "features/consumer/Consumer.tsx",
    source:
      `import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { ${start} ` +
      Array.from(
        { length: 24 },
        (_, index) => `const f${index + 1} = flag ? f${index} : f${index};`
      ).join(" ") +
      " return <span>{f24()}</span>; }",
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <span>",
    noHit: "unread",
  })),
  {
    name: "bounded status transfer keeps a callable leaf reachable beyond an alias cycle",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { let first; const second = flag ? first : () => statusLabel(status); first = flag ? second : second; return <span>{first()}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <span>",
    noHit: "unread",
  },
  {
    name: "bounded status transfer keeps a plain callable alias cycle finite",
    file: "features/consumer/Consumer.tsx",
    source:
      'export function Head({flag}) { let first; const second = flag ? first : () => "plain"; first = flag ? second : second; return <span>{first()}</span>; }',
  },
  ...[
    [
      "an HTML attribute receiver",
      '<div dangerouslySetInnerHTML={{__html: parts.map(p => p.text).join("")}} />',
    ],
    [
      "a spread HTML receiver",
      '<div {...{dangerouslySetInnerHTML: {__html: parts.map(p => p.text).join("")}}} />',
    ],
    ["a spread children receiver", '<span {...{children: parts.map(p => p.text).join("")}} />'],
  ].map(([form, drawing]) => ({
    name: `bounded status transfer keeps unread mutation through ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const parts = [{text: "plain"}]; record(parts[0], statusLabel(status)); return ${drawing}; }`,
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
    noHit: "status words drawn",
  })),
  ...[
    ["a bare HTML payload", 'const html = {__html: "plain"};', "html"],
    ["a nested selected HTML payload", 'const box = {html: {__html: "plain"}};', "box.html"],
  ].map(([form, binding, payload]) => ({
    name: `bounded status transfer keeps unread mutation of ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { ${binding} record(${payload}, statusLabel(status)); return <div dangerouslySetInnerHTML={${payload}} />; }`,
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
    noHit: "status words drawn",
  })),
  {
    name: "bounded status transfer does not draw an unread HTML metadata receiver",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const parts = [{text: "plain"}]; record(parts[0], statusLabel(status)); return <div dangerouslySetInnerHTML={{__html: "plain", metadata: parts.map(p => p.text).join("")}} />; }',
  },
  {
    name: "bounded status transfer separates unread metadata from nested HTML content",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {html: {__html: "plain", metadata: {text: "plain"}}}; record(box.html.metadata, statusLabel(status)); return <div dangerouslySetInnerHTML={box.html} />; }',
  },
  ...[
    ["a declared function", "function read() { return box.text; }", "read()"],
    ["a bound arrow", "const read = () => box.text;", "read()"],
    ["a directly displayed useMemo callback", "", "useMemo(() => box.text, [])"],
    [
      "mutually recursive declared functions",
      "function read() { return flag ? again() : box.text; } function again() { return read(); }",
      "again()",
    ],
  ].map(([form, binding, drawing]) => ({
    name: `bounded status transfer keeps unread mutation through the displayed return of ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {useMemo} from "react"; import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const box = {text: "plain"}; record(box, statusLabel(status)); ${binding} return <span>{${drawing}}</span>; }`,
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
    noHit: "status words drawn",
  })),
  ...[
    ["a declared function", "function read() { return box.text; }", "read()"],
    ["a bound arrow", "const read = () => box.text;", "read()"],
    ["a useMemo callback", "", "useMemo(() => box.text, [])"],
  ].map(([form, binding, value]) => ({
    name: `bounded status transfer does not mutate a primitive copied from ${form}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {useMemo} from "react"; import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; ${binding} const copied = ${value}; record(box, statusLabel(status)); return <span>{copied}</span>; }`,
  })),
  {
    name: "bounded status transfer keeps a displayed function return's unread sibling separate",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; function read() { return box.shown.text; } record(box.other, statusLabel(status)); return <span>{read()}</span>; }',
  },
  ...[
    ["a selected local arrow", "[() => statusLabel(status)]", "a24[0]()", "?"],
    ["a selected words function", "[statusLabel]", "a24[0](status)", "?"],
    ["a selected displayed value", "[statusLabel(status)]", "a24[0]", "?"],
    [
      "a late selected callable leaf",
      'flag ? [() => "plain"] : [() => statusLabel(status)]',
      "a24[0]()",
      "?",
    ],
    ["a nullish selected local arrow", "[() => statusLabel(status)]", "a24[0]()", "??"],
    ["a logical selected displayed value", "[statusLabel(status)]", "a24[0]", "||"],
  ].map(([form, start, drawing, operator]) => ({
    name: `bounded status transfer resolves a shared container DAG with ${form}`,
    file: "features/consumer/Consumer.tsx",
    source:
      `import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const a0 = ${start}; ` +
      Array.from({ length: 24 }, (_, index) =>
        operator === "?"
          ? `const a${index + 1} = flag ? a${index} : a${index};`
          : `const a${index + 1} = a${index} ${operator} a${index};`
      ).join(" ") +
      ` return <span>{${drawing}}</span>; }`,
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <span>",
    noHit: "unread",
  })),
  {
    name: "bounded status transfer reuses a selected DAG reached through different ancestor routes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const a0 = [() => "plain"]; const a1 = [() => statusLabel(status)]; ' +
      Array.from(
        { length: 23 },
        (_, index) => `const a${index + 2} = flag ? a${index + 1} : a${index};`
      ).join(" ") +
      " return <span>{a24[0]()}</span>; }",
    hits: ["outside-the-set status"],
    outputHas: "status words drawn in <span>",
    noHit: "unread",
  },
  ...[
    ["a callable", '[() => statusLabel(status), () => "plain"]', "a24[1]()"],
    ["a displayed value", '[statusLabel(status), "plain"]', "a24[1]"],
  ].map(([form, start, drawing]) => ({
    name: `bounded status transfer keeps the plain field of a shared selected DAG for ${form}`,
    file: "features/consumer/Consumer.tsx",
    source:
      `import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const a0 = ${start}; ` +
      Array.from(
        { length: 24 },
        (_, index) => `const a${index + 1} = flag ? a${index} : a${index};`
      ).join(" ") +
      ` return <span>{${drawing}}</span>; }`,
  })),
];
for (const row of cases)
  test(
    row.name,
    async () => {
      const built = fixture();
      const file = row.file ?? "features/consumer/PrivateProbe.tsx";
      built.files[file] = `${built.files[file] ?? ""}${row.source}\n`;
      const result = await census(treeOf(built));
      if (row.hits) {
        expect(result.code, result.output).toBe(1);
        for (const hit of row.hits)
          expect(
            result.hits.some((line) => line.includes(`: ${hit}:`)),
            result.output
          ).toBe(true);
      } else {
        expect(result.hits).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
      if (row.outputHas !== undefined) expect(result.output).toContain(row.outputHas);
      const { noHit } = row;
      if (noHit !== undefined) expect(result.hits.some((line) => line.includes(noHit))).toBe(false);
    },
    rowLimit("short")
  );

for (const [name, change, expected] of [
  [
    "duplicate-definition",
    (built: Fixture) => {
      built.files["components/list/status-glyph.ts"] += "export function StatusPill() {}\n";
    },
    "duplicate-definition status",
  ],
  [
    "missing-part",
    (built: Fixture) => {
      delete built.files["components/list/priority.tsx"];
    },
    "missing-part priority",
  ],
  [
    "a missing declared name is a missing-part",
    (built: Fixture) => {
      built.files["components/list/priority.tsx"] = built.files[
        "components/list/priority.tsx"
      ].replace("export const PriorityTag = 1;", "");
    },
    "missing-part priority",
  ],
  [
    "a missing required view part fails",
    (built: Fixture) => {
      built.files["features/project/IssuesTable.tsx"] = "export const Page = () => null;";
    },
    "view-misses-part issue-row",
  ],
  [
    "view-misses-part",
    (built: Fixture) => {
      built.files["features/project/IssueBoard.tsx"] = "export const Page = () => null;";
    },
    "view-misses-part issue-card",
  ],
  [
    "member-misses-part",
    (built: Fixture) => {
      built.files["features/consumer/Consumer.tsx"] = "export const Consumer = () => null;";
    },
    "member-misses-part status",
  ],
  [
    "stale-member",
    (built: Fixture) => {
      delete built.files["features/consumer/Consumer.tsx"];
    },
    "stale-member status",
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      change(built);
      const result = await census(treeOf(built));
      expect(result.code, result.output).toBe(1);
      expect(
        result.hits.some((line) => line.includes(`: ${expected}:`)),
        result.output
      ).toBe(true);
    },
    rowLimit("short")
  );

for (const exception of productionTable.exceptions)
  test(
    `stale-exception: ${exception.file}`,
    async () => {
      const built = fixture(true);
      built.files[exception.file] = built.files[exception.file].replace(
        exception.elements[0].text,
        ""
      );
      // The TypeScript tree, not a failed parse check, must expose the now-absent exact exception.
      if (exception.elements[0].kind === "JsxAttribute")
        built.files[exception.file] = "export const Surface = () => <div/>;";
      if (exception.file === "components/list/holder.tsx")
        built.files[exception.file] = built.files[exception.file].replace("date</time>", "");
      const result = await census(treeOf(built));
      expect(result.code, result.output).toBe(1);
      expect(
        result.hits.some((line) =>
          line.startsWith(`hit ${exception.file}: stale-exception ${exception.part}:`)
        ),
        result.output
      ).toBe(true);
    },
    rowLimit("short")
  );

test(
  "a stale exception fails",
  async () => {
    const built = fixture(true);
    built.files["components/Pill.tsx"] = built.files["components/Pill.tsx"].replace(
      "statusPill.text",
      "statusPill.changed"
    );
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(result.output).toContain("stale-exception status");
  },
  rowLimit("short")
);

for (const [name, extra, expected] of [
  ["the shared Pill status tone exception passes", "", 0],
  [
    "a second raw statusPill use in Pill.tsx fails",
    "\nexport const privatePill = statusPill.bg;\n",
    1,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture(true);
      built.files["components/Pill.tsx"] += extra;
      const result = await census(treeOf(built));
      expect(result.code, result.output).toBe(expected);
      if (expected) expect(result.output).toContain("outside-the-set status");
      else expect(result.hits).toEqual([]);
    },
    rowLimit("short")
  );

// TypeScript names some kinds' numbers twice (244 is `VariableStatement` and `FirstStatement`),
// and an exception names its element by either.
test(
  "an exception whose element kind is an aliased name matches its element",
  async () => {
    const built = fixture();
    const file = "features/consumer/PrivateProbe.tsx";
    built.table.exceptions = [
      {
        file,
        part: "priority",
        rule: "outside-the-set",
        reason: "a fixture's raw priority badge",
        elements: [
          { kind: "ImportSpecifier", text: "priorityBadge" },
          { kind: "VariableStatement", text: "const tone = priorityBadge[1];" },
        ],
      },
    ];
    built.files[file] =
      'import {priorityBadge} from "../../theme/classes";\nconst tone = priorityBadge[1];\n';
    const result = await census(treeOf(built));
    expect(result.hits).toEqual([]);
    expect(result.code, result.output).toBe(0);
    expect(result.output).toContain("count exceptions used: 1");
  },
  rowLimit("short")
);

for (const [name, tableText] of [
  ["missing", undefined],
  ["invalid JSON", "{"],
  ["wrong shape", "{}"],
] as const)
  test(
    name === "missing"
      ? "a missing or malformed table fails"
      : `a missing or malformed table fails: ${name}`,
    async () => {
      const tree = { ...treeOf(fixture()) };
      if (tableText === undefined) delete tree[tableFile];
      else tree[tableFile] = tableText;
      const result = await census(tree);
      expect(result.code).toBe(1);
      expect(result.output).toContain("UNKNOWN:");
    },
    rowLimit("short")
  );

for (const kind of ["unknown", "duplicate"] as const)
  test(
    kind === "unknown"
      ? "an unknown or duplicate part fails"
      : `an unknown or duplicate part fails: ${kind}`,
    async () => {
      const built = fixture();
      if (kind === "unknown") built.table.parts[0].part = "unknown";
      else built.table.parts.push(structuredClone(built.table.parts[0]));
      const result = await census(treeOf(built));
      expect(result.code).toBe(1);
      expect(result.output).toContain("UNKNOWN:");
      expect(result.output).toContain("unknown or duplicate part");
    },
    rowLimit("short")
  );

test(
  "a mark whose two files export six forms prints one definition and no hit",
  async () => {
    const built = fixture();
    const age = built.table.parts.find((part) => part.part === "age");
    if (!age) throw new Error("fixture needs age");
    age.forms = ["one", "two", "three", "four", "five", "six"];
    for (const [index, form] of age.forms.entries())
      built.files[age.files[index % 2]] +=
        `export const Form${index} = () => <time data-list-part="age" data-list-form="${form}"/>;\n`;
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(0);
    expect(result.hits).toEqual([]);
    expect(
      result.output.split("\n").filter((line) => line.startsWith("definition age:"))
    ).toHaveLength(1);
    expect(result.output).toContain(
      "definition age: components/list/age.tsx, components/list/relative-time.ts"
    );
  },
  rowLimit("short")
);

test(
  "a tree with features/issues-list prints its view chains",
  async () => {
    const built = fixture();
    built.files["features/issues-list/IssuesList.tsx"] =
      'import {IssuesTable} from "../project/IssuesTable"; export const Page = () => <IssuesTable/>;';
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(0);
    expect(result.output).toContain(
      "view issues-list takes issue-row: features/issues-list/IssuesList.tsx -> features/project/IssuesTable.tsx -> components/list/IssueRow.tsx"
    );
    expect(result.output).not.toContain("not at this head");
  },
  rowLimit("short")
);

test(
  "view chains pass through components but not unrelated feature helpers",
  async () => {
    const built = fixture();
    built.files["features/project/IssuesTable.tsx"] =
      'import {Bridge} from "../../components/Bridge"; void Bridge;';
    built.files["components/Bridge.tsx"] = imports(
      built.table,
      "components/Bridge.tsx",
      viewOf(built.table, "issues-tab").expected
    );
    built.files["features/hidden/Helper.tsx"] = imports(built.table, "features/hidden/Helper.tsx", [
      "issue-card",
    ]);
    built.files["features/project/IssueBoard.tsx"] =
      'import {Helper} from "../hidden/Helper"; void Helper;';
    const result = await census(treeOf(built));
    expect(result.output).toContain(
      "view issues-tab takes issue-row: features/project/IssuesTable.tsx -> components/Bridge.tsx -> components/list/IssueRow.tsx"
    );
    expect(result.output).toContain("view-misses-part issue-card: view board");
  },
  rowLimit("short")
);

test(
  "non-production files cannot define parts or drawing signals",
  async () => {
    const built = fixture();
    for (const file of [
      "Copy.test.tsx",
      "Copy.spec.tsx",
      "Copy.e2e.tsx",
      "Copy.fixture.tsx",
      "Copy.coverage.tsx",
      "__tests__/Copy.tsx",
    ])
      built.files[`features/inbox/${file}`] = "export function ShortRowFrame() {return <input/>;}";
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(0);
    expect(result.hits).toEqual([]);
  },
  rowLimit("short")
);

test(
  "a raw binding resolves through a renamed re-export",
  async () => {
    const built = fixture();
    built.files["components/tones.ts"] = 'export {priorityBadge as tone} from "../theme/classes";';
    built.files["features/consumer/PrivateProbe.tsx"] =
      'import {tone as colour} from "../../components/tones"; export const wrong = colour[1];';
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(
      result.hits.some(
        (line) =>
          line.startsWith("hit features/consumer/PrivateProbe.tsx:") &&
          line.includes("outside-the-set priority")
      ),
      result.output
    ).toBe(true);
  },
  rowLimit("short")
);

test(
  "status words drawn through a renamed re-export of statusLabel fail",
  async () => {
    const built = fixture();
    built.files["features/consumer/words.ts"] =
      'export {statusLabel as statusWords} from "../project/board-model";';
    built.files["features/consumer/Consumer.tsx"] +=
      'import {statusWords} from "./words"; export const Head = ({status}) => <span>{statusWords(status)}</span>;\n';
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(
      result.hits.some(
        (line) =>
          line.startsWith("hit features/consumer/Consumer.tsx:") &&
          line.includes("outside-the-set status: status words drawn in <span>")
      ),
      result.output
    ).toBe(true);
  },
  rowLimit("short")
);

// The status words rule runs only where the table's status part names the `words` drawing, as
// the labels rules run only where the labels part names theirs; a `words` drawing with no words
// source is a table the census cannot read.
for (const [name, dropped] of [
  ["a table whose status part names no words drawing does not refuse status words", "drawing"],
  ["a status part whose words drawing has no words source is a malformed table", "words"],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const status = built.table.parts.find((part) => part.part === "status");
      if (!status) throw new Error("fixture needs status");
      delete status[dropped];
      built.files["features/consumer/Consumer.tsx"] +=
        'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{statusLabel(status)}</span>;\n';
      const result = await census(treeOf(built));
      if (dropped === "drawing") {
        expect(result.hits).toEqual([]);
        expect(result.code, result.output).toBe(0);
      } else {
        expect(result.code).toBe(1);
        expect(result.output).toContain("UNKNOWN:");
        expect(result.output).toContain("fields of status");
      }
    },
    rowLimit("short")
  );

const originCases: {
  name: string;
  files: Record<string, string>;
  binding: string;
  tag?: string;
  refused: boolean;
}[] = [
  {
    name: "an own issueStatusWord export after stars refuses a private board heading",
    files: {
      "features/issue-page/page-words.ts":
        'export * from "./probe-origin-other"; export function issueStatusWord(status) { return status; }',
      "features/issue-page/probe-origin-other.ts": "export const unrelated = 1;",
    },
    binding: 'import {issueStatusWord as probeWords} from "../issue-page/page-words";',
    refused: true,
  },
  {
    name: "a statusLabel from a later star refuses a private board heading",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./probe-origin-other"; export * from "./board-model";',
      "features/project/probe-origin-other.ts": "export const unrelated = 1;",
    },
    binding: 'import {statusLabel as probeWords} from "./probe-origin-words";',
    refused: true,
  },
  {
    name: "a destructured require of a named re-export refuses a private board heading",
    files: {
      "features/project/probe-origin-words.ts": 'export {statusLabel} from "./board-model";',
    },
    binding: 'const {statusLabel: probeWords} = require("./probe-origin-words");',
    refused: true,
  },
  {
    name: "an explicit statusLabel re-export after stars refuses a private board heading",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./probe-origin-other"; export {statusLabel} from "./board-model";',
      "features/project/probe-origin-other.ts": 'export const statusLabel = () => "plain";',
    },
    binding: 'import {statusLabel as probeWords} from "./probe-origin-words";',
    refused: true,
  },
  {
    name: "an own statusLabel export hides a star's status words",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./board-model"; export const statusLabel = () => "plain";',
    },
    binding: 'import {statusLabel as probeWords} from "./probe-origin-words";',
    refused: false,
  },
  {
    name: "a destructured namespace follows a named statusLabel re-export",
    files: {
      "features/project/probe-origin-words.ts": 'export {statusLabel} from "./board-model";',
    },
    binding:
      'import * as words from "./probe-origin-words"; const {statusLabel: probeWords} = words;',
    refused: true,
  },
  {
    name: "a quoted destructured require follows a named statusLabel re-export",
    files: {
      "features/project/probe-origin-words.ts": 'export {statusLabel} from "./board-model";',
    },
    binding: 'const {"statusLabel": probeWords} = require("./probe-origin-words");',
    refused: true,
  },
  {
    name: "a literal computed require key of statusLabel refuses a private board heading",
    files: {},
    binding: 'const {["statusLabel"]: probeWords} = require("./board-model");',
    refused: true,
  },
  {
    name: "a destructured dynamic import follows a named statusLabel re-export",
    files: {
      "features/project/probe-origin-words.ts": 'export {statusLabel} from "./board-model";',
    },
    // A static import cannot exercise destructuring an awaited module namespace.
    binding: 'const {statusLabel: probeWords} = await import("./probe-origin-words");',
    refused: true,
  },
  {
    name: "a cyclic first star does not hide a later statusLabel export",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./probe-origin-cycle"; export * from "./board-model";',
      "features/project/probe-origin-cycle.ts": 'export * from "./probe-origin-words";',
    },
    binding: 'import {statusLabel as probeWords} from "./probe-origin-words";',
    refused: true,
  },
  {
    name: "a first star without an unrelated export does not make it status words",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./board-model"; export * from "./probe-origin-other";',
      "features/project/probe-origin-other.ts": 'export const unrelated = () => "plain";',
    },
    binding: 'import {unrelated as probeWords} from "./probe-origin-words";',
    refused: false,
  },
  {
    name: "a literal computed key naming an unrelated export is not status words",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./board-model"; export * from "./probe-origin-other";',
      "features/project/probe-origin-other.ts": 'export const unrelated = () => "plain";',
    },
    binding: 'const {["unrelated"]: probeWords} = require("./probe-origin-words");',
    refused: false,
  },
  {
    name: "status words resolved after stars inside the canonical status part are accepted",
    files: {
      "features/issue-page/page-words.ts":
        'export * from "./probe-origin-other"; export function issueStatusWord(status) { return status; }',
      "features/issue-page/probe-origin-other.ts": "export const unrelated = 1;",
    },
    binding:
      'import {issueStatusWord as probeWords} from "../issue-page/page-words"; import {StatusPill} from "../../components/list/status";',
    tag: "StatusPill",
    refused: false,
  },
  {
    name: "a canonical status drawing through a later star keeps its ownership",
    files: {
      "features/project/probe-origin-words.ts":
        'export * from "./probe-origin-other"; export * from "../../components/list/status";',
      "features/project/probe-origin-other.ts": "export const unrelated = 1;",
    },
    binding:
      'import {StatusPill as Mark} from "./probe-origin-words"; import {statusLabel as probeWords} from "./board-model";',
    tag: "Mark",
    refused: false,
  },
];
for (const row of originCases)
  test(
    row.name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      const rail = "features/project/CollapsedColumn.tsx";
      built.table.inventory = [
        { file: board, parts: ["status"] },
        { file: rail, parts: ["status"] },
      ];
      built.files["features/project/board-model.ts"] =
        "export function statusLabel(status) { return status; }";
      Object.assign(built.files, row.files);
      built.files[rail] =
        `${imports(built.table, rail, ["status"])}export const CollapsedColumn = () => null;\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const tag = row.tag ?? "span";
      built.files[board] =
        `${imports(built.table, board, others)}` +
        'import {CollapsedColumn} from "./CollapsedColumn";\n' +
        `${row.binding}\n` +
        `export const ColumnHead = ({column}) => <header><${tag}>{probeWords(column.status)}</${tag}><CollapsedColumn/></header>;\n`;
      const result = await census(treeOf(built));
      if (row.refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

for (const snapshotFirst of [true, false])
  test(
    `bounded status transfer isolates return memos with the ${snapshotFirst ? "snapshot" : "drawing"} read first`,
    async () => {
      const built = fixture();
      const file = "features/consumer/Consumer.tsx";
      const snapshot = "<span>{copied}</span>";
      const drawing = "<span>{read()}</span>";
      const source = [
        built.files[file],
        'import {record} from "../shared/record";',
        'import {statusLabel} from "../project/board-model";',
        "export function Head({status}) {",
        'const box = {text: "plain"};',
        "function read() { return box.text; }",
        "const copied = read();",
        "record(box, statusLabel(status));",
        "return <>",
        ...(snapshotFirst ? [snapshot, drawing] : [drawing, snapshot]),
        "</>;",
        "}",
      ].join("\n");
      built.files[file] = source;
      const result = await census(treeOf(built));
      const lines = source.split("\n");
      const snapshotLine = lines.indexOf(snapshot) + 1;
      const drawingLine = lines.indexOf(drawing) + 1;
      expect(result.code, result.output).toBe(1);
      expect(
        result.hits.some((hit) =>
          hit.startsWith(
            `hit ${file}:${drawingLine}: outside-the-set status: status words may reach <span> through an unread call of record`
          )
        ),
        result.output
      ).toBe(true);
      expect(
        result.hits.some((hit) => hit.startsWith(`hit ${file}:${snapshotLine}:`)),
        result.output
      ).toBe(false);
      expect(result.output).not.toContain("status words drawn");
    },
    rowLimit("short")
  );

test("selected container DAGs keep unique candidates and route-sensitive cycle results", () => {
  const source = ts.createSourceFile(
    "selection.ts",
    [
      'const a0 = flag ? [() => "plain"] : [() => statusLabel(status)];',
      ...Array.from(
        { length: 24 },
        (_, index) => `const a${index + 1} = flag ? a${index} : a${index};`
      ),
      "const probe = a24;",
      "let first = second;",
      "let second = first;",
      "const box = {label: words};",
      "box.self = box;",
      "const nested = box.self.self;",
      'const fields = {shown: {plain: "plain"}};',
      "fields.shown.words = words;",
      "const fieldProbe = fields;",
      "const spread = [...entries, words];",
      "const entries = [spread];",
      "const spreadProbe = entries;",
    ].join("\n"),
    ts.ScriptTarget.Latest,
    true
  );
  const values = valueAnalysis(
    moduleIdentity({ sources: new Map([[source.fileName, source]]), canonical: new Set() })
  );
  const declarations = source.statements.flatMap((statement) =>
    ts.isVariableStatement(statement) ? [...statement.declarationList.declarations] : []
  );
  const initializer = (name: string) => {
    const declaration = declarations.find(
      (item) => ts.isIdentifier(item.name) && item.name.text === name
    );
    if (!declaration?.initializer) throw new Error(`missing selection fixture ${name}`);
    return declaration.initializer;
  };
  expect(values.selected(initializer("probe"), ["0"]).map((value) => value.getText())).toEqual([
    '() => "plain"',
    "() => statusLabel(status)",
  ]);
  expect(values.selected(initializer("second"), ["text"])).toEqual([initializer("second")]);
  expect(values.selected(initializer("first"), ["text"])).toEqual([initializer("first")]);
  expect(values.selected(initializer("nested"), ["label"]).map((value) => value.getText())).toEqual(
    ["words"]
  );
  expect(
    values.selected(initializer("fieldProbe"), ["shown"]).map((value) => value.getText())
  ).toEqual(['{plain: "plain"}']);
  expect(
    values.selected(initializer("fieldProbe"), ["shown"], true).map((value) => value.getText())
  ).toEqual(['{plain: "plain"}', "words"]);
  const entries = initializer("entries");
  if (!ts.isArrayLiteralExpression(entries)) throw new Error("missing spread selection fixture");
  expect(values.selected(entries.elements[0], ["1"]).map((value) => value.getText())).toEqual([
    "words",
  ]);
  expect(
    values.selected(initializer("spreadProbe"), ["0", "1"]).map((value) => value.getText())
  ).toEqual(["spread", "words"]);
});

test("holder DAGs retain distinct written fields and handed call arguments", () => {
  const source = ts.createSourceFile(
    "holders.ts",
    [
      "const box = {left: {}, right: {}, other: {}};",
      "const pair = [box.left, box.right];",
      "const holder = {pair};",
      "holder.pair[0].text = words;",
      "record(holder.pair[0], holder.pair[1]);",
      "holder.pair[0].touch();",
      "const probe = box;",
    ].join("\n"),
    ts.ScriptTarget.Latest,
    true
  );
  const values = valueAnalysis(
    moduleIdentity({ sources: new Map([[source.fileName, source]]), canonical: new Set() })
  );
  const declarations = source.statements.flatMap((statement) =>
    ts.isVariableStatement(statement) ? [...statement.declarationList.declarations] : []
  );
  const probe = declarations.find(
    (item) => ts.isIdentifier(item.name) && item.name.text === "probe"
  )?.initializer;
  if (!probe || !ts.isIdentifier(probe)) throw new Error("missing holder fixture probe");
  for (const field of ["left", "right"])
    expect(values.selected(probe, [field, "text"]).map((value) => value.getText())).toEqual([
      "words",
    ]);
  expect(values.selected(probe, ["other", "text"])).toEqual([]);
  expect(
    values
      .handed(probe)
      .map(({ path, call, argument }) => [
        path.join("."),
        call.expression.getText(),
        argument?.getText(),
      ])
  ).toEqual([
    ["left", "record", "holder.pair[0]"],
    ["left", "record", "holder.pair[1]"],
    ["left", "holder.pair[0].touch", undefined],
    ["right", "record", "holder.pair[0]"],
    ["right", "record", "holder.pair[1]"],
    ["right", "holder.pair[0].touch", undefined],
  ]);
});

for (const readFirst of ["first", "second"] as const)
  test(`holder cycles retain writes and calls with ${readFirst} read first`, () => {
    const source = ts.createSourceFile(
      "holder-cycle.ts",
      [
        "let first = {};",
        "let second = first;",
        "first = second;",
        "first.text = firstWords;",
        "second.text = secondWords;",
        "firstCall(first);",
        "secondCall(second);",
      ].join("\n"),
      ts.ScriptTarget.Latest,
      true
    );
    const values = valueAnalysis(
      moduleIdentity({ sources: new Map([[source.fileName, source]]), canonical: new Set() })
    );
    const declarations = source.statements.flatMap((statement) =>
      ts.isVariableStatement(statement) ? [...statement.declarationList.declarations] : []
    );
    for (const name of readFirst === "first" ? ["first", "second"] : ["second", "first"]) {
      const identifier = declarations.find(
        (item) => ts.isIdentifier(item.name) && item.name.text === name
      )?.name;
      if (!identifier || !ts.isIdentifier(identifier))
        throw new Error(`missing holder cycle fixture ${name}`);
      expect(
        values
          .bound(identifier)
          .map((value) => value.getText())
          .filter((text) => text === "firstWords" || text === "secondWords")
      ).toEqual(name === "first" ? ["firstWords", "secondWords"] : ["secondWords", "firstWords"]);
      expect(values.handed(identifier).map(({ call }) => call.expression.getText())).toEqual(
        name === "first" ? ["firstCall", "secondCall"] : ["secondCall", "firstCall"]
      );
    }
  });

test(
  "repeated holders preserve the first-seen unread-call diagnostic",
  async () => {
    const built = fixture();
    const file = "features/consumer/Consumer.tsx";
    built.files[file] = [
      built.files[file],
      'import {first, second} from "../shared/record";',
      'import {statusLabel} from "../project/board-model";',
      "export function Head({status}) {",
      'const box = {text: ""};',
      "const left = [box, box];",
      "const right = [box];",
      "const shared = {left, right};",
      "second(shared.right[0], statusLabel(status));",
      "first(shared.left[0], statusLabel(status));",
      "return <span>{box.text}</span>;",
      "}",
    ].join("\n");
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(result.hits, result.output).toEqual([
      expect.stringMatching(
        /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words may reach <span> through an unread call of first$/
      ),
    ]);
  },
  rowLimit("short")
);

for (const readFirst of ["first", "second"] as const)
  test(`path-changing holder cycles retain paths with ${readFirst} read first`, () => {
    const source = ts.createSourceFile(
      "path-changing-holder-cycle.ts",
      [
        "let first = {};",
        "let second = {first};",
        "first = {second};",
        "firstCall(first.second.first.x);",
      ].join("\n"),
      ts.ScriptTarget.Latest,
      true
    );
    const values = valueAnalysis(
      moduleIdentity({ sources: new Map([[source.fileName, source]]), canonical: new Set() })
    );
    const declarations = source.statements.flatMap((statement) =>
      ts.isVariableStatement(statement) ? [...statement.declarationList.declarations] : []
    );
    for (const name of readFirst === "first" ? ["first", "second"] : ["second", "first"]) {
      const identifier = declarations.find(
        (item) => ts.isIdentifier(item.name) && item.name.text === name
      )?.name;
      if (!identifier || !ts.isIdentifier(identifier))
        throw new Error(`missing path-changing holder cycle fixture ${name}`);
      expect(
        values
          .handed(identifier)
          .map(({ path, call, argument }) => [
            path.join("."),
            call.expression.getText(),
            argument?.getText(),
          ])
      ).toEqual([
        [name === "first" ? "second.first.x" : "first.x", "firstCall", "first.second.first.x"],
      ]);
    }
  });
