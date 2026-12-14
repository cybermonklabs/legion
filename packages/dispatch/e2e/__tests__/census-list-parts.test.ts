import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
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
    files["features/artifacts/DeletedDocument.tsx"] =
      `export const Deleted = () => ${exceptionOf(table, "features/artifacts/DeletedDocument.tsx").elements[0].text}date</time>;\n`;
    files["features/steps/StepsTab.tsx"] =
      "export function Time({at}) { if (!at) return <time>{at}</time>; return <time dateTime={at} title={date.toLocaleString()}>date</time>; }\n";
    files["features/refs/dispatch-time.tsx"] =
      `export function AgentTime({instant, hover}) { return ${exceptionOf(table, "features/refs/dispatch-time.tsx").elements[0].text}date</time>; }\n`;
    files["features/search/blocks/TimelineBlock.tsx"] =
      `export function TimelineBlock({at}) { return ${exceptionOf(table, "features/search/blocks/TimelineBlock.tsx").elements[0].text}date</time>; }\n`;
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
    // The two status picks whose choice-label callbacks take exact exceptions, each element as
    // its production file writes it, inside a fragment that stays valid once it is removed.
    files["features/issue/IssueHeader.tsx"] +=
      `\nimport { MultiSelect } from "../../components/MultiSelect";\nimport { statusText } from "../project/board-model";\nexport const StatusPick = ({ label }) => <>${exceptionOf(table, "features/issue/IssueHeader.tsx").elements[0].text}</>;\n`;
    files["features/search/SearchPalette.tsx"] +=
      `\nimport { MultiSelect } from "../../components/MultiSelect";\nimport { statusText } from "../project/board-model";\nexport const StatusList = () => <>${exceptionOf(table, "features/search/SearchPalette.tsx").elements[0].text}</>;\n`;
    files["features/project/board-keys.ts"] =
      `import { statusLabel } from "./board-model";\nexport function announceMove(key, status, position, count) {\nreturn status === "done" ? \`\${key} → \${statusLabel(status)}, closed\` : \`\${key} → \${statusLabel(status)}, position \${position} of \${count}\`;\n}\n`;
    files["features/project/IssueBoard.tsx"] +=
      '\nimport { announceMove } from "./board-keys";\nexport function BoardAnnouncements({key, target, position, column, setAnnouncement, announcement}) {\nconst placed = () => { setAnnouncement(announceMove(key, target.status, position + 1, column.length)); };\nreturn <p aria-label="Board announcements" aria-live="polite" className="sr-only" role="status">{announcement}</p>;\n}\n';
    files["features/issue/parent-status/ParentStatusDialog.tsx"] =
      'import { statusText } from "../../project/board-model";\nexport function ParentStatusDialog({question}) { return <span>{statusText(question.status)}</span>; }\n';
    files["features/project/IssueBoard.tsx"] +=
      '\nimport { ParentStatusDialog } from "../issue/parent-status/ParentStatusDialog";\nexport const BoardQuestion = ({question}) => <><ParentStatusDialog question={question} /></>;\n';
    files["features/issue/parent-status/useParentStatusMove.ts"] =
      'import { statusText } from "../../project/board-model";\nimport { useKeyedWrite } from "../../writes/useKeyedWrite";\nexport function useParentStatusMove() {\nconst change = useKeyedWrite({ label: ({ input, key }) => key + " set to " + statusText(input.status) });\nreturn { move: change.mutateAsync, question: undefined };\n}\n';
    files["features/project/board-moves.ts"] =
      'import { useParentStatusMove } from "../issue/parent-status/useParentStatusMove";\nexport function useBoardMoves(project, labels, isVisible) {\nconst parentStatus = useParentStatusMove();\nreturn { error: null, moveCard: parentStatus.move, moveCardToLane: parentStatus.move, question: parentStatus.question };\n}\n';
    files["features/project/IssueBoard.tsx"] +=
      '\nimport { useBoardMoves } from "./board-moves";\nexport function BoardMoveActions({project, labels, isVisible}) {\nconst { error, moveCard, moveCardToLane, question } = useBoardMoves(project, labels, isVisible);\nreturn null;\n}\n';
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
    expect(result.output).toContain(`count exceptions used: ${built.table.exceptions.length}`);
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
  // A namespace's member read at a quoted key, at an element access or a computed destructuring
  // key, and a module loaded by a quoted specifier read the same up to parentheses, in a status
  // member that no declared view lists.
  ...[
    ["a namespace import read at a quoted key", "", 'probeBoard["statusText"](status)'],
    [
      "a namespace import read at a parenthesised quoted key",
      "",
      'probeBoard[("statusText")](status)',
    ],
    [
      "a namespace import destructured at a computed quoted key",
      'const {["statusText"]: probeWords} = probeBoard;',
      "probeWords(status)",
    ],
    [
      "a namespace import destructured at a parenthesised computed quoted key",
      'const {[("statusText")]: probeWords} = probeBoard;',
      "probeWords(status)",
    ],
  ].map(([form, binding, drawn]) => ({
    name: `status words drawn through ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import * as probeBoard from "../project/board-model"; ${binding} export const Head = ({status}) => <span>{${drawn}}</span>;`,
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  })),
  ...[
    ["a quoted specifier", '"../project/board-model"'],
    ["a parenthesised quoted specifier", '("../project/board-model")'],
  ].map(([form, specifier]) => ({
    name: `status words drawn through a require of ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `const probeBoard = require(${specifier}); export const Head = ({status}) => <span>{probeBoard.statusText(status)}</span>;`,
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  })),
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
    [
      "let",
      "let label = statusLabel(status);",
      "status words in the initializer of label at features/consumer/Consumer.tsx:3",
    ],
    [
      "a later assignment",
      "let label: string; label = statusLabel(status);",
      "status words in an assignment to label at features/consumer/Consumer.tsx:3",
    ],
    [
      "an object pattern",
      "const {label} = {count: 1, label: statusLabel(status)};",
      "status words in a literal in the initializer of {label} at features/consumer/Consumer.tsx:3",
    ],
    [
      "an array pattern",
      "const [label] = [statusLabel(status)];",
      "status words in a literal in the initializer of [label] at features/consumer/Consumer.tsx:3",
    ],
    [
      "a parenthesised initializer",
      "const label = (statusLabel(status) as string);",
      "status words drawn in <span>",
    ],
    [
      "a name bound to another",
      "const words = statusLabel(status); const label = words;",
      "status words drawn in <span>",
    ],
  ].map(([form, binding, words]) => ({
    name: `status words bound through ${form} and drawn in an intrinsic element fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; export function Head({status}) { ${binding} return <span>{label}</span>; }`,
    hits: ["outside-the-set status"],
    outputHas: `outside-the-set status: ${words}`,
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
    name: "a status member's bound status words held in a literal beside a status mark and an attribute fail",
    file: "features/consumer/Consumer.tsx",
    source: `import {StatusRail} from "../../components/list/status"; import {statusLabel} from "../project/board-model"; export function Rail({status}) { const label = statusLabel(status); const {count} = {count: 2, label}; const pill = <StatusPill>{label}</StatusPill>; return <section aria-label={\`\${label} (collapsed)\`}><StatusRail>{label}</StatusRail><span>{pill}</span><span>{count}</span></section>; }`,
    hits: ["outside-the-set status"],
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
    name: "a primitive copy of a field overwritten with status words fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; let copied = box.text; copied = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words handed to a discarded string replace fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = "plain"; label.replace("x", statusLabel(status)); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words written to a field through an object alias fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; const alias = box; alias.text = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in an assignment to alias.text at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words written to a field of a drawn local fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; box["text"] = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      'outside-the-set status: status words in an assignment to box["text"] at features/consumer/Consumer.tsx:3',
  },
  {
    name: "status words a shorthand default of a destructuring assignment writes fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, source}) { let label; ({label = statusLabel(status)} = source); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in the default of label at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words a shorthand property of a drawn object holds fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = statusLabel(status); const box = {label}; return <span>{box.label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in a literal in the initializer of box at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words written into an object a shorthand destructuring assignment aliases fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {alias: {text: "plain"}}; let alias; ({alias} = box); alias.text = statusLabel(status); return <span>{box.alias.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in an assignment to alias.text at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words a for-of declaration iterates fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { for (const label of [statusLabel(status)]) return <span>{label}</span>; return null; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in a literal in a loop at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words a parameter's default holds fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, label = statusLabel(status)}) { return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in the default of label at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words written to another field of an object holding a drawn string fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = "plain"; const box = {text: label}; box.other = statusLabel(status); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words written to another field of an object holding a drawn object fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const inner = {text: "plain"}; const box = {inner}; box.other = statusLabel(status); return <span>{inner.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words written inside a drawn object through an object holding it fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const inner = {text: "plain"}; const box = {inner}; box.inner.text = statusLabel(status); return <span>{inner.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in an assignment to box.inner.text at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words written to a field through a parameter default alias fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; function change(alias = box) { alias.text = statusLabel(status); } change(); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in an assignment to alias.text at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words written to a field through a for-of alias fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; for (const alias of [box]) alias.text = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in an assignment to alias.text at features/consumer/Consumer.tsx:3",
  },
  // A status member's own status words in a block-bodied useMemo, a function of its file that
  // returns them, a state setter or Object.assign into a drawn object, each beside a drawing in
  // an intrinsic element: each source fails where it stands.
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
    name: "a status member's choice-label callbacks calling status words handed to MultiSelect fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useCallback} from "react"; import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; export function Pick({statuses}) { const labelOf = (status) => statusText(status); const byCallback = useCallback((status) => statusText(status), []); return <><MultiSelect optionLabel={statusText} options={statuses}/><MultiSelect optionLabel={(status) => statusText(status)} options={statuses}/><MultiSelect optionLabel={labelOf} options={statuses}/><MultiSelect optionLabel={byCallback} options={statuses}/></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words a block-bodied useMemo computes and logs but does not return fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useMemo} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const tone = useMemo(() => { const words = statusLabel(status); console.info(words); return "neutral"; }, [status]); return <span>{tone}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words a block handed to a call the census does not follow fail in the block's return",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useWords} from "../shared/words"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = useWords(() => { return statusLabel(status); }); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "status words in a return at features/consumer/Consumer.tsx:3",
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
    name: "status words a named function handed to a call the census does not follow fail in the function's return",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({statuses}) { const words = (status) => statusLabel(status); return <span>{statuses.map(words)}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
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
    name: "status words in an array-held local wrapper fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const labels = [(s: IssueStatus) => statusLabel(s)]; return <span>{labels[0](status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a selected local callback fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({statuses}: {statuses: IssueStatus[]}) { const labels = [(s: IssueStatus) => statusLabel(s)]; return <span>{statuses.map(labels[0])}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a literal argument spread fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export const Head = ({statuses}: {statuses: IssueStatus[]}) => <span>{statuses.map(...[statusLabel] as const)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a selected HTML payload fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {html: {__html: statusLabel(status)}}; return <div dangerouslySetInnerHTML={box.html} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in an unrelated field write fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text: string; other?: string} = {text: "plain"}; box.other = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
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
    name: "a named-object spread of status words as title metadata fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {title: statusLabel(status)}; return <span {...props}>plain</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a named-object children spread on a native option fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {children: statusLabel(status)}; return <select><option {...props} /></select>; }',
    hits: ["outside-the-set status"],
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
    name: "a plain object-literal getter beside a status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { get text(): string { return "plain"; }, other: statusLabel(status) }; return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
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
    name: "a plain object-literal method beside a status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { other: statusLabel(status), text(): string { return "plain"; } }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a source function handed in an aliased object argument fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const apply = ({f}: {f: (s: IssueStatus) => string}) => f(status); const opts = {f: statusLabel}; return <span>{apply(opts)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a source function handed in an array argument fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const apply = ([f]: [(s: IssueStatus) => string]) => f(status); return <span>{apply([statusLabel])}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class method fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { constructor(private status: IssueStatus) {} words(): string { return statusLabel(this.status); } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).words()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class field a constructor writes fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { label: string; constructor(status: IssueStatus) { this.label = statusLabel(status); } get text(): string { return this.label; } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a static class getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { static status: IssueStatus = "in_progress"; static get text(): string { return statusLabel(HeadWords.status); } } export function Head() { return <span>{HeadWords.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an Object.defineProperty value fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text?: string} = {}; Object.defineProperty(box, "text", {value: statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an Object.defineProperties getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text?: string} = {}; Object.defineProperties(box, {text: {get: () => statusLabel(status)}}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an object-literal method that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { other: statusLabel(status), text(): string { return this.other; } }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function-expression field that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { other: statusLabel(status), text: function (this: {other: string}): string { return this.other; } }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "an Object.defineProperty status field beside a displayed plain field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text: string; other?: string} = {text: "plain"}; Object.defineProperty(box, "other", {get: () => statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain class getter beside a status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { other: string; constructor(status: IssueStatus) { this.other = statusLabel(status); } get text(): string { return "plain"; } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain function-expression field beside a status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { other: statusLabel(status), text: function (): string { return "plain"; } }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through Reflect.set fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text?: string} = {}; Reflect.set(box, "text", statusLabel(status)); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a Proxy getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = new Proxy({} as {text?: string}, {get: () => statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a Reflect.defineProperty getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text?: string} = {}; Reflect.defineProperty(box, "text", {get: () => statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a named property descriptor fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text?: string} = {}; const descriptor = {get: () => statusLabel(status)}; Object.defineProperty(box, "text", descriptor); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through this bound by call fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function Words(this: {label: string}) { return <span>{this.label}</span>; } export function Head({status}: {status: IssueStatus}) { return Words.call({label: statusLabel(status)}); }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain class method beside a status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { other = statusLabel("in_progress"); words(): string { return "plain"; } } export function Head() { const h = new HeadWords(); return <span>{h.words()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method of a factory's result fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function make(label: string) { return { text(): string { return label; } }; } export function Head({status}: {status: IssueStatus}) { const box = make(statusLabel(status)); return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method of a class built with status words fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { constructor(private label: string) {} text(): string { return this.label; } } export function Head({status}: {status: IssueStatus}) { const words = new HeadWords(statusLabel(status)); return <span>{words.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an outside write into a method's object fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { label: "plain", text(): string { return this.label; } }; box.label = statusLabel(status); return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method of a spread copy fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const base = { label: "plain", text(): string { return this.label; } }; const other = {...base, label: statusLabel(status)}; return <span>{other.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a borrowed method fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const plain = { label: "plain", text(): string { return this.label; } }; const box = { label: statusLabel(status), text: plain.text }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an argument that reads a method's receiver fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { label: statusLabel(status), text(v: string): string { return v; } }; function read(): string { return box.text(box.label); } return <span>{read()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a subclass method override fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Base { text(): string { return this.word(); } word(): string { return "plain"; } } class Sub extends Base { constructor(private status: IssueStatus) { super(); } word(): string { return statusLabel(this.status); } } export function Head({status}: {status: IssueStatus}) { return <span>{new Sub(status).text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a subclass field override fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class Base { label = "plain"; get text(): string { return this.label; } } class Sub extends Base { label = statusLabel("in_progress"); } export function Head() { return <span>{new Sub().text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a super call to a base parameter property fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Base { constructor(public label: string) {} } class Sub extends Base { constructor(status: IssueStatus) { super(statusLabel(status)); } } export function Head({status}: {status: IssueStatus}) { return <span>{new Sub(status).label}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a super getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class Base { get text(): string { return statusLabel("in_progress"); } } class Sub extends Base { get text(): string { return super.text; } } export function Head() { return <span>{new Sub().text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class component's setState fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {Component} from "react"; import {type IssueStatus, statusLabel} from "../project/board-model"; export class Head extends Component<{status: IssueStatus}> { state = {label: ""}; componentDidMount() { this.setState({label: statusLabel(this.props.status)}); } render() { return <span>{this.state.label}</span>; } }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a constructor that calls a writing method fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { label = "plain"; constructor(status: IssueStatus) { this.set(statusLabel(status)); } set(v: string): void { this.label = v; } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).label}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through Object.assign into this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { text = "plain"; constructor(status: IssueStatus) { Object.assign(this, {text: statusLabel(status)}); } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a private accessor pair written from outside fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Box { #t = "plain"; set label(v: string) { this.#t = v; } get text(): string { return this.#t; } } export function Head({status}: {status: IssueStatus}) { const box = new Box(); box.label = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a whole displayed class instance fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { label = statusLabel("in_progress"); } export function Head() { return <span>{JSON.stringify(new HeadWords())}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class instance handed as an argument fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { constructor(private status: IssueStatus) {} words(): string { return statusLabel(this.status); } } export function Head({status}: {status: IssueStatus}) { const apply = (h: HeadWords) => h.words(); return <span>{apply(new HeadWords(status))}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a private method returning words fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { constructor(private status: IssueStatus) {} #words(): string { return statusLabel(this.status); } text(): string { return this.#words(); } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a generator fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function* gen(status: IssueStatus) { yield statusLabel(status); } export function Head({status}: {status: IssueStatus}) { return <span>{[...gen(status)]}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a tagged template fails",
    file: "features/consumer/Consumer.tsx",
    source: `import {type IssueStatus, statusLabel} from "../project/board-model"; function tag(_: TemplateStringsArray, s: IssueStatus): string { return statusLabel(s); } export function Head({status}: {status: IssueStatus}) { return <span>{tag\`\${status}\`}</span>; }`,
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a descriptor getter that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {label?: string; text?: string} = {}; box.label = statusLabel(status); Object.defineProperty(box, "text", { get: function () { return this.label; } }); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a static method that reads an outside write fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { static label = "plain"; static text(): string { return this.label; } } HeadWords.label = statusLabel("in_progress"); export function Head() { return <span>{HeadWords.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a define on a class prototype fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { declare text: string; } Object.defineProperty(HeadWords.prototype, "text", {get: () => statusLabel("in_progress")}); export function Head() { return <span>{new HeadWords().text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through this bound by Reflect.apply fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function Words(this: {label: string}) { return <span>{this.label}</span>; } export function Head({status}: {status: IssueStatus}) { return Reflect.apply(Words, {label: statusLabel(status)}, []); }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a bound class method fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { constructor(private status: IssueStatus) {} words(): string { return statusLabel(this.status); } } export function Head({status}: {status: IssueStatus}) { const h = new HeadWords(status); const f = h.words.bind(h); return <span>{f()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class getter that reads a new of its class fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Crumb { constructor(private status: IssueStatus, private depth: number) {} get label(): string { return this.depth > 0 ? new Crumb(this.status, this.depth - 1).label : statusLabel(this.status); } } export function Head({status}: {status: IssueStatus}) { return <span>{new Crumb(status, 2).label}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a static method an outside write replaces fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { static plain(): string { return "plain"; } static text(): string { return this.plain(); } } HeadWords.plain = () => statusLabel("in_progress"); export function Head() { return <span>{HeadWords.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an instance method an outside write replaces fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { plain(): string { return "plain"; } text(): string { return this.plain(); } } export function Head({status}: {status: IssueStatus}) { const h = new HeadWords(); h.plain = () => statusLabel(status); return <span>{h.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain private helper beside a status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { other = statusLabel("in_progress"); #plain(): string { return "plain"; } text(): string { return this.#plain(); } } export function Head() { return <span>{new HeadWords().text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain static getter beside a status static field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class HeadWords { static other = statusLabel("in_progress"); static get text(): string { return "plain"; } } export function Head() { return <span>{HeadWords.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a Reflect.set status field beside a displayed plain field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {text: string; other?: string} = {text: "plain"}; Reflect.set(box, "other", statusLabel(status)); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a second this read in an object-literal method fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { plain: "plain", label: statusLabel(status), text(): string { return this.plain + this.label; } }; return <span>{box.text()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a second this read in an object-literal getter fails",
    file: "features/consumer/Consumer.tsx",
    source: `import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { plain: "plain", label: statusLabel(status), get text(): string { return \`\${this.plain} \${this.label}\`; } }; return <span>{box.text}</span>; }`,
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter of a nested object literal that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { inner: { label: statusLabel(status), get text(): string { return this.label; } } }; return <span>{box.inner.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter of a let-held object literal that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { let box = { label: statusLabel(status), get text(): string { return this.label; } }; return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter of an object literal in an array that reads this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const boxes = [{ label: statusLabel(status), get text(): string { return this.label; } }]; return <span>{boxes[0].text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter that reads this of an object literal also handed whole fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { label: statusLabel(status), get text(): string { return this.label; } }; console.info(box); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a constructor that writes its argument to outer state fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class HeadWords { constructor(label: string) { last = label; } get text(): string { return last; } } export function Head({status}: {status: IssueStatus}) { const words = new HeadWords(statusLabel(status)); return <span>{words.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a new of a function constructor fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function Box(this: {text: string}, status: IssueStatus) { this.text = statusLabel(status); } export function Head({status}: {status: IssueStatus}) { return <span>{new Box(status).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function that writes into the object it is handed fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; function patch(x: {text: string}) { x.text = statusLabel("in_progress"); } export function Head() { const box = {text: "plain"}; patch(box); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method of an Object.assign source fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head() { const box: {text?: () => string} = {}; Object.assign(box, { text(): string { return statusLabel("in_progress"); } }); return <span>{box.text!()}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a getter of an Object.assign source fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head() { const box: {text?: string} = {}; Object.assign(box, { get text(): string { return statusLabel("in_progress"); } }); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an object-literal method lent to a define getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { label: "plain", text(): string { return this.label; } }; const other: {label: string; shown?: string} = {label: statusLabel(status)}; Object.defineProperty(other, "shown", {get: box.text}); return <span>{other.shown}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a comparison-only class getter beside a displayed plain field passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Row { constructor(private status: IssueStatus, private title: string) {} get done(): boolean { return statusLabel(this.status) === "Done"; } get text(): string { return this.title; } } export function Head({status}: {status: IssueStatus}) { const row = new Row(status, "plain"); return <span>{row.text}</span>; }',
  },
  {
    name: "a class component drawing status words inside StatusPill beside a plain title passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {Component} from "react"; import {StatusPill} from "../../components/list/status"; import {type IssueStatus, statusLabel} from "../project/board-model"; export class Head extends Component<{status: IssueStatus; title: string}> { render() { return <><StatusPill>{statusLabel(this.props.status)}</StatusPill><span>{this.props.title}</span></>; } }',
  },
  {
    name: "an exact base instance's plain chain beside an overriding subclass fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; class Base { get text(): string { return this.word(); } word(): string { return "plain"; } } class Loud extends Base { word(): string { return statusLabel("in_progress"); } } export function Head() { return <span>{new Base().text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a handed function's write to an unrelated field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; function patch(x: {text: string; other?: string}) { x.other = statusLabel("in_progress"); } export function Head() { const box = {text: "plain"}; patch(box); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a write into a let-held object literal its getter reads through this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { let box = { label: "plain", get text(): string { return this.label; } }; box.label = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a write into an object literal also handed whole that its getter reads through this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { label: "plain", get text(): string { return this.label; } }; console.info(box); box.label = statusLabel(status); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a write into a nested object literal its getter reads through this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { inner: { label: "plain", get text(): string { return this.label; } } }; box.inner.label = statusLabel(status); return <span>{box.inner.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a plain object-literal method beside a lent handler fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { label: statusLabel(status), plain: "plain", text(): string { return this.plain; }, handle(): void {} }; return <><button onClick={box.handle}>x</button><span>{box.text()}</span></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a destructured class field callback that is then called fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Words { labelOf = (s: IssueStatus): string => statusLabel(s); } export function Head({status}: {status: IssueStatus}) { const {labelOf} = new Words(); return <span>{labelOf(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an aliased class field callback that is then called fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class Words { labelOf = (s: IssueStatus): string => statusLabel(s); } export function Head({status}: {status: IssueStatus}) { const words = new Words(); const fn = words.labelOf; return <span>{fn(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a write through a local alias of this in a constructor fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; class HeadWords { label = "plain"; constructor(status: IssueStatus) { const self = this; self.label = statusLabel(status); } get text(): string { return this.label; } } export function Head({status}: {status: IssueStatus}) { return <span>{new HeadWords(status).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a constructor that stores status words in outer state through a method call fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; const registry = new Map<string, string>(); class Row { constructor(private status: IssueStatus, private key: string) { registry.set(key, statusLabel(status)); } get text(): string { return registry.get(this.key) ?? ""; } } export function Head({status}: {status: IssueStatus}) { return <span>{new Row(status, "k").text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function of the file that writes its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { remember(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function of the file a class constructor calls to write an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } class Row { constructor(status: IssueStatus) { remember(statusLabel(status)); } } export function Head({status}: {status: IssueStatus}) { new Row(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an Object.assign source method lent to a define getter on another object fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const target: {label: string; text?: () => string} = {label: "plain"}; Object.assign(target, { text(): string { return this.label; } }); const other: {label: string; shown?: string} = {label: statusLabel(status)}; Object.defineProperty(other, "shown", {get: target.text}); return <span>{other.shown}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an object method that writes its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const api = { remember(s: string) { last = s; } }; export function Head({status}: {status: IssueStatus}) { api.remember(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a constructor that writes its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Keeper { constructor(s: string) { last = s; } } export function Head({status}: {status: IssueStatus}) { new Keeper(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function that mutates an outer array with its parameter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; const items: string[] = []; function add(s: string) { items.push(s); } export function Head({status}: {status: IssueStatus}) { add(statusLabel(status)); return <span>{items.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an inline callback that writes its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { [statusLabel(status)].forEach((s) => { last = s; }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a named callback that writes its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { [statusLabel(status)].forEach(remember); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an aliased function that writes its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { const save = remember; save(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a function writing only a plain argument to an outer displayed name passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head() { remember("plain"); return <span>{last}</span>; }',
  },
  {
    name: "status transfer through an Object.assign field-target method lent to a define getter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box: {inner: {label: string; text?: () => string}} = {inner: {label: "plain"}}; Object.assign(box.inner, { text(): string { return this.label; } }); const other: {label: string; shown?: string} = {label: statusLabel(status)}; Object.defineProperty(other, "shown", {get: box.inner.text}); return <span>{other.shown}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an Object.assign target method lent through an alias fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const target: {label: string; text?: () => string} = {label: "plain"}; Object.assign(target, { text(): string { return this.label; } }); const t = target; const other: {label: string; shown?: string} = {label: statusLabel(status)}; Object.defineProperty(other, "shown", {get: t.text}); return <span>{other.shown}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an object-literal setter writing its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const box = { set label(v: string) { last = v; } }; export function Head({status}: {status: IssueStatus}) { box.label = statusLabel(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class setter writing its parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Box { set label(v: string) { last = v; } } export function Head({status}: {status: IssueStatus}) { const box = new Box(); box.label = statusLabel(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through super passing words to a constructor's parameter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Base { constructor(s: string) { last = s; } } class Sub extends Base { constructor(status: IssueStatus) { super(statusLabel(status)); } } export function Head({status}: {status: IssueStatus}) { new Sub(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a tagged template writing a substitution to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source: `import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function tag(_: TemplateStringsArray, s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { tag\`\${statusLabel(status)}\`; return <span>{last}</span>; }`,
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a call of a function-typed parameter writing an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } function run(fn: (s: string) => void, status: IssueStatus) { fn(statusLabel(status)); } export function Head({status}: {status: IssueStatus}) { run(remember, status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  ...[
    ["the plain span first", "<><span>{first}</span><span>{second}</span></>"],
    ["the status span first", "<><span>{second}</span><span>{first}</span></>"],
  ].map(([order, drawing]) => ({
    name: `status words handed to one of two functions that write their first argument to outer names fail with ${order}`,
    file: "features/consumer/Consumer.tsx",
    source: `import {type IssueStatus, statusLabel} from "../project/board-model"; let first = "plain"; let second = "plain"; function keepFirst() { first = arguments[0]; } function keepSecond() { second = arguments[0]; } export function Head({status}: {status: IssueStatus}) { keepFirst("plain"); keepSecond(statusLabel(status)); return ${drawing}; }`,
    hits: ["outside-the-set status"],
  })),
  {
    name: "status transfer through apply writing a parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { remember.apply(undefined, [statusLabel(status)]); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a called bound function writing a parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { const save = remember.bind(undefined, statusLabel(status)); save(); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through Reflect.apply writing a parameter to an outer name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(s: string) { last = s; } export function Head({status}: {status: IssueStatus}) { Reflect.apply(remember, undefined, [statusLabel(status)]); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a same-file JSX component drawing its title prop fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; function Title({title}: {title: string}) { return <span>{title}</span>; } export function Head({status}: {status: IssueStatus}) { return <Title title={statusLabel(status)} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a handed destructured callback writing only the plain selected title to a displayed array fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const rows = [{title: "plain", label: statusLabel(status)}]; const cells: string[] = []; rows.forEach(({title}) => { cells.push(title); }); return <span>{cells.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a handed callback writing the selected title to a displayed array fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const rows = [{title: statusLabel(status), label: "plain"}]; const cells: string[] = []; rows.forEach(({title}) => { cells.push(title); }); return <span>{cells.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "status words in a literal in the initializer of rows at features/consumer/Consumer.tsx:3",
    noHit: "status words drawn",
  },
  {
    name: "a handed identifier callback writing only the plain selected title to a displayed array fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const rows = [{title: "plain", label: statusLabel(status)}]; const cells: string[] = []; rows.forEach((row) => { cells.push(row.title); }); return <span>{cells.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a direct identifier parameter writing only a plain selected title to an outer displayed name fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function remember(item: {title: string; label: string}) { last = item.title; } export function Head({status}: {status: IssueStatus}) { remember({title: "plain", label: statusLabel(status)}); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method called on a class instance fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Keeper { count = 0; save(v: string): void { this.count += 1; last = v; } } export function Head({status}: {status: IssueStatus}) { const keeper = new Keeper(); keeper.save(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a method called on this from a constructor fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Keeper { save(v: string): void { last = v; } constructor(status: IssueStatus) { this.save(statusLabel(status)); } } export function Head({status}: {status: IssueStatus}) { new Keeper(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a handler pushed into a registry and run by an unresolved call fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const handlers: ((s: string) => void)[] = []; function register(cb: (s: string) => void) { handlers.push(cb); } register((s) => { last = s; }); export function Head({status}: {status: IssueStatus}) { handlers.forEach((h) => h(statusLabel(status))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a handler kept in a Map and run by an unresolved call fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const fns = new Map<string, (s: string) => void>(); fns.set("k", (s) => { last = s; }); export function Head({status}: {status: IssueStatus}) { fns.get("k")!(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a callback prop of a memo-wrapped component fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {memo} from "react"; import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const Child = memo(function Child({onPick}: {onPick: (s: string) => void}) { onPick(statusLabel("in_progress")); return null; }); export function Head() { return <><Child onPick={(s: string) => { last = s; }} /><span>{last}</span></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a Proxy set trap fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const box = new Proxy({} as {label?: string}, { set(_t, _k, v: string) { last = v; return true; } }); export function Head({status}: {status: IssueStatus}) { box.label = statusLabel(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a base setter written through super fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Base { set label(v: string) { last = v; } } class Sub extends Base { constructor(status: IssueStatus) { super(); super.label = statusLabel(status); } } export function Head({status}: {status: IssueStatus}) { new Sub(status); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a value a generator's next hands its yield fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; function* keep() { const s: string = yield; last = s; } export function Head({status}: {status: IssueStatus}) { const it = keep(); it.next(); it.next(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a recursive call at a deeper field path fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; type Node = {title: string; child?: Node}; function walk(node: Node) { last = node.title; if (node.child) walk(node.child); } export function Head({status}: {status: IssueStatus}) { walk({title: "plain", child: {title: statusLabel(status)}}); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "an intrinsic element's handler beside a state setter handed only plain values passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useState} from "react"; import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { const [shown, setLast] = useState("plain"); setLast("plain"); return <><button aria-label={statusLabel(status)} onClick={(e) => { last = String(e.type); }}>x</button><span>{last}</span><span>{shown}</span></>; }',
  },
  {
    name: "status transfer through an imported call running a callback beside a status array fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { each([statusLabel(status)], (s: string) => { last = s; }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of each",
  },
  {
    name: "an imported call running a callback beside a plain array passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { each(["plain"], (s: string) => { last = s; }); return <span aria-label={statusLabel(status)}>{last}</span>; }',
  },
  {
    name: "status transfer through a callback calling a status function an imported call hands it fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { each([statusLabel], (f: (s: IssueStatus) => string) => { last = f(status); }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "status words through an unread call of each",
  },
  {
    name: "status transfer through a Map handler chosen beside a fallback function fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const fns = new Map<string, (s: string) => void>(); fns.set("k", (s) => { last = s; }); function fallback(_s: string) {} export function Head({status}: {status: IssueStatus}) { (fns.get("k") ?? fallback)(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a registry handler chosen beside a local function fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const handlers: ((s: string) => void)[] = []; handlers.push((s) => { last = s; }); function local(_s: string) {} export function Head({status, flag}: {status: IssueStatus; flag: boolean}) { (flag ? local : handlers[0])(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class prototype method pushed into a registry and run fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Keeper { save(v: string): void { last = v; } } const handlers: ((v: string) => void)[] = []; handlers.push(Keeper.prototype.save); export function Head({status}: {status: IssueStatus}) { handlers.forEach((h) => h(statusLabel(status))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through this of a function written into an unresolved object fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {makeHolder} from "../shared/holder"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { const obj: {label?: string; run?: () => void} = makeHolder(); obj.run = function (this: {label?: string}) { last = this.label ?? ""; }; obj.label = statusLabel(status); obj.run!(); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a handler a logical assignment stores fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {holder} from "../shared/holder"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { holder.handler ??= (s: string) => { last = s; }; holder.handler?.(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a callback of a component nested inside StatusPill fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {memo} from "react"; import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const Local = memo(function Local({label, onPick}: {label: string; onPick: (s: string) => void}) { onPick(label); return null; }); export function Head({status}: {status: IssueStatus}) { return <><StatusPill><Local label={statusLabel(status)} onPick={(s: string) => { last = s; }} /></StatusPill><span>{last}</span></>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread render of <Local>",
  },
  {
    name: "status transfer through a handler added to an imported store and run fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {createStore} from "../shared/store"; let last = "plain"; const store = createStore(); store.add((s: string) => { last = s; }); export function Head({status}: {status: IssueStatus}) { store.run(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a choice-label function beside a filter pick that a state setter prop receives fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useState} from "react"; import {MultiSelect} from "../../components/MultiSelect"; import {ControlRow} from "../../components/list/ControlRow"; import {filterChips} from "../shared/filters"; import {statusLabel} from "../project/board-model"; type Filters = {status?: string}; function useNarrowing({filters, onFilters}: {filters: Filters; onFilters: (next: Filters) => void}) { const set = (patch: Filters) => onFilters({...filters, ...patch}); return {children: () => <MultiSelect onPick={(status: string) => set({status})} optionLabel={statusLabel} options={["todo"]} />}; } export function Palette() { const [filters, setFilters] = useState<Filters>({}); const narrowing = useNarrowing({filters, onFilters: setFilters}); const narrowings = filterChips(filters); return <ControlRow chips={narrowings.map(({label, name}: {label: string; name: string}) => ({key: name, label, remove: () => setFilters({...filters, status: undefined})}))} trigger={{...narrowing, count: narrowings.length}} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a choice-label function beside a status pick inside a StatusPill render prop fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {MultiSelect} from "../../components/MultiSelect"; import {useDrafts} from "../shared/useDrafts"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({issue, update}: {issue: {status: IssueStatus}; update: () => void}) { const drafts = useDrafts(issue, update); const requestStatus = (status: string) => { drafts.requestStatusSubmit(status); }; return <><h1>{drafts.title}</h1><StatusPill>{(label: string) => <MultiSelect onPick={(picked: string) => requestStatus(picked)} optionLabel={statusLabel} value={issue.status}>{label}</MultiSelect>}</StatusPill></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a callback a constructor stores through this and an instance calls fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Box { run: (s: string) => void; constructor(run: (s: string) => void) { this.run = run; } } export function Head({status}: {status: IssueStatus}) { const box = new Box((s) => { last = s; }); box.run(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a callback written on an instance and called through this fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Emitter { handler?: (s: string) => void; fire(v: string): void { this.handler?.(v); } } export function Head({status}: {status: IssueStatus}) { const e = new Emitter(); e.handler = (s) => { last = s; }; e.fire(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a status function an imported call is handed beside a callback fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { each([status], statusLabel, (s: string) => { last = s; }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of each",
  },
  {
    name: "status transfer through a same-file formatter an imported call is handed beside a callback fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { each([status], (x: IssueStatus) => statusLabel(x), (s: string) => { last = s; }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a status function a callback passes on uncalled to an imported formatter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; import {format} from "../shared/format"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { each([statusLabel], (fmt: (s: IssueStatus) => string) => { last = format(status, fmt); }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a listener set handed to an open call and run fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const listeners = new Set<(s: string) => void>(); listeners.add((s) => { last = s; }); export function Head({status}: {status: IssueStatus}) { Array.from(listeners).forEach((h) => h(statusLabel(status))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through this of a function a precise method call runs fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { const obj: {label: string; run?: () => void} = {label: "plain"}; obj.run = function (this: {label: string}) { last = this.label; }; obj.label = statusLabel(status); obj.run(); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through Reflect.apply of an unresolved registry handler fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const handlers: ((s: string) => void)[] = []; handlers.push((s) => { last = s; }); export function Head({status}: {status: IssueStatus}) { Reflect.apply(handlers[0], undefined, [statusLabel(status)]); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "an uncalled status function a held callback meets beside a status mark fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; export function Head({statuses}: {statuses: IssueStatus[]}) { statuses.forEach((s) => { last = s; }); return <><StatusPill>{statuses.map(statusLabel)}</StatusPill><span>{last}</span></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a registry written into another object and run there fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const registry = {handlers: [] as ((s: string) => void)[]}; const bus: {reg?: typeof registry} = {}; bus.reg = registry; registry.handlers.push((s) => { last = s; }); export function Head({status}: {status: IssueStatus}) { bus.reg?.handlers.forEach((h) => h(statusLabel(status))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through listeners a later-declared function gets through a parameter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const listeners = new Set<(s: string) => void>(); listeners.add((s) => { last = s; }); export function Head({status}: {status: IssueStatus}) { run((x) => Array.from(x), statusLabel(status)); return <span>{last}</span>; } function run(get: (x: Set<(s: string) => void>) => ((s: string) => void)[], v: string) { get(listeners).forEach((h) => h(v)); }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through listeners an earlier-declared function gets through a parameter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const listeners = new Set<(s: string) => void>(); listeners.add((s) => { last = s; }); function run(get: (x: Set<(s: string) => void>) => ((s: string) => void)[], v: string) { get(listeners).forEach((h) => h(v)); } export function Head({status}: {status: IssueStatus}) { run((x) => Array.from(x), statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function a handed factory returns fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {createStore} from "../shared/store"; let last = "plain"; const store = createStore(() => ({ put: (s: string) => { last = s; } })); export function Head({status}: {status: IssueStatus}) { store.put(statusLabel(status)); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a function read past four fields fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const rows = [{cells: [{actions: {edit: (s: string) => { last = s; }}}]}]; export function Head({status}: {status: IssueStatus}) { rows.forEach((row) => row.cells.forEach((cell) => cell.actions.edit(statusLabel(status)))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class member read past four fields fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Editor { edit(s: string): void { last = s; } } const rows = [{cells: [{actions: {editor: new Editor()}}]}]; export function Head({status}: {status: IssueStatus}) { rows.forEach((row) => row.cells.forEach((cell) => cell.actions.editor.edit(statusLabel(status)))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a class constructed past four fields fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; class Recorder { constructor(s: string) { last = s; } } const rows = [{cells: [{actions: {Recorder}}]}]; export function Head({status}: {status: IssueStatus}) { rows.forEach((row) => row.cells.forEach((cell) => new cell.actions.Recorder(statusLabel(status)))); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through a handed bound function read past four fields fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; import {each} from "../shared/iter"; let last = "plain"; const rows = [{cells: [{actions: {edit: (s: string) => { last = s; }}}]}]; export function Head({status}: {status: IssueStatus}) { rows.forEach((row) => { row.cells.forEach((cell) => { each([statusLabel(status)], cell.actions.edit.bind(undefined)); }); }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status transfer through an object-literal setter read past four fields fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; const rows = [{cells: [{actions: {editor: {set text(s: string) { last = s; }}}}]}]; export function Head({status}: {status: IssueStatus}) { rows.forEach((row) => { row.cells.forEach((cell) => { cell.actions.editor.text = statusLabel(status); }); }); return <span>{last}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a file whose status sources are all inert passes beside a callback cycle",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type ReactNode, useState} from "react"; import {StatusPill} from "../../components/list/status"; import {type IssueStatus, statusLabel} from "../project/board-model"; type Row = {key: string; status: IssueStatus}; function List({rows, children}: {rows: Row[]; children: (row: Row, start: (row: Row) => void) => ReactNode}) { const [busy, setBusy] = useState<Record<string, Row>>({}); const start = (row: Row) => setBusy((current) => ({...current, [row.key]: row})); const visible = [...rows]; for (const row of Object.values(busy)) if (!visible.some((other) => other.key === row.key)) visible.splice(0, 0, row); return <ul>{visible.map((row) => <li key={row.key}>{children(row, start)}</li>)}</ul>; } function Item({row, start}: {row: Row; start: (row: Row) => void}) { return <div aria-label={statusLabel(row.status)}><StatusPill>{statusLabel(row.status)}</StatusPill><button onClick={() => start(row)} type="button">{row.key}</button></div>; } export function Head({rows}: {rows: Row[]}) { return <List rows={rows}>{(row, start) => <Item row={row} start={start} />}</List>; }',
  },
  {
    name: "status words assigned inside a status mark child and drawn elsewhere fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { return <><StatusPill>{(last = statusLabel(status))}</StatusPill><span>{last}</span></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a const drawn in a status mark and also in a span fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const label = statusLabel(status); return <><StatusPill>{label}</StatusPill><span>{label}</span></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words a component inside a status mark hands to a same-file callback beside them fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {Truncated} from "../shared/Truncated"; import {type IssueStatus, statusLabel} from "../project/board-model"; let last = "plain"; export function Head({status}: {status: IssueStatus}) { return <><StatusPill><Truncated onShow={(text: string) => { last = text; }}>{statusLabel(status)}</Truncated></StatusPill><span>{last}</span></>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words spoken by a render prop calling the status function its component hands back fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {Formatter} from "../shared/Formatter"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { return <Formatter fn={statusLabel} render={(f: (s: IssueStatus) => string) => <span>{f(status)}</span>} />; }',
    hits: ["outside-the-set status"],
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
    name: "a getter overriding an earlier spread status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {...{text: statusLabel(status)}, get text(): string { return "plain"; }}; return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a setter overriding an earlier spread status field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {...{text: statusLabel(status)}, set text(v: string) {}}; return <span>{String(box.text)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a method's parameter default in a whole displayed object fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = { fmt(v: string = statusLabel(status)): string { return "plain"; } }; return <span>{JSON.stringify(box)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "explicit children beside a named-object children spread fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const props = {children: statusLabel(status)}; return <span {...props}>plain</span>; }',
    hits: ["outside-the-set status"],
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
    name: "status words a block-bodied useMemo returns fail in a return, not as an unread call",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useMemo} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const label = useMemo(() => { return statusLabel(status); }, [status]); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in a return at features/consumer/Consumer.tsx:3",
    noHit: "unread",
  },
  {
    name: "status words Object.assign writes into a drawn object fail as an unread call of Object.assign",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: ""}; Object.assign(box, {text: statusLabel(status)}); return <span>{box.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words through an unread call of Object.assign",
    noHit: "status words drawn",
  },
  {
    // The fixture's header takes the file's first two lines, so the row's first line, which
    // holds the return, is line 3.
    name: "status words two functions of the file return through each other fail on the line of the return",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; function a(s) { return s ? b(s) : statusLabel(s); } function b(s) { return a(s); } export const First = ({x}) => <span>{a(x)}</span>;\nexport const Second = ({x}) => <span>{b(x)}</span>;',
    hits: ["outside-the-set status"],
    outputHas:
      "Consumer.tsx:3: outside-the-set status: status words in a return at features/consumer/Consumer.tsx:3",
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
      "status words in a literal in the initializer of html at features/consumer/Consumer.tsx:3",
    ],
    [
      "a dangerouslySetInnerHTML set by a spread written in place",
      "export const Head = ({status}) => <div {...{dangerouslySetInnerHTML: {__html: statusLabel(status)}}} />;",
      "status words drawn in <div dangerouslySetInnerHTML>",
    ],
    [
      "a dangerouslySetInnerHTML __html reached through a function",
      'export const Head = ({statuses}) => <div dangerouslySetInnerHTML={{__html: statuses.map((status) => statusLabel(status)).join(", ")}} />;',
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    ],
  ].map(([form, source, words]) => ({
    name: `status words in ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
    outputHas: words,
  })),
  {
    name: "status words only in a dangerouslySetInnerHTML payload's other properties fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const html = {__html: "plain", metadata: statusLabel(status)}; return <><div dangerouslySetInnerHTML={html} /><div dangerouslySetInnerHTML={{__html: "plain", metadata: statusLabel(status)}} /></>; }',
    hits: ["outside-the-set status"],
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
    name: "status words handed to one call's result beside another call's drawn result fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect} from "react"; import {useBox} from "../shared/useBox"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const first = useBox(); const second = useBox(); useEffect(() => { first.set(statusLabel(status)); }, [status]); return <span>{second.value}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words a useState setter writes fail as an unread call of setLabel",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useEffect, useState} from "react"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [label, setLabel] = useState(""); useEffect(() => { setLabel(statusLabel(status)); }, [status]); return <span>{label}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words through an unread call of setLabel",
    noHit: "status words drawn",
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
    name: "a comma-wrapped formatter whose last operand is no status word function fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{(Date.now(), statusLabel, plainLabel)(status)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "an unrelated formatter callback in a private span is no hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; export const Head = ({statuses}) => <span>{statuses.map(plainLabel)}</span>;',
  },
  {
    name: "status words in an intrinsic element's spread title fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span {...{title: statusLabel(status)}} />;',
    hits: ["outside-the-set status"],
  },
  {
    name: "a status member's useCallback of statusLabel handed to MultiSelect fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {useCallback} from "react"; import {MultiSelect} from "../../components/MultiSelect"; import {statusLabel} from "../project/board-model"; export function Pick({statuses}) { const labelOf = useCallback(statusLabel, []); return <MultiSelect optionLabel={labelOf} options={statuses}/>; }',
    hits: ["outside-the-set status"],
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
      "a plain formatter callback selected from a mixed array",
      "export const Head = ({statuses}) => <span>{statuses.map([statusLabel, plainLabel][1])}</span>;",
    ],
  ].map(([form, source]) => ({
    name: `${form} fails`,
    file: "features/consumer/Consumer.tsx",
    source: `import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
  })),
  ...[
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
  ].map(([form, source]) => ({
    name: `${form} is no status word hit`,
    file: "features/consumer/Consumer.tsx",
    source: `import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; ${source}`,
  })),
  {
    name: "status words in a native option's spread children fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Pick = ({status}) => <select><option {...{children: statusLabel(status)}} /></select>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in spread children inside the canonical mark fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <StatusPill><span {...{children: statusLabel(status)}} /></StatusPill>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "a wrapped literal selector of the plain formatter's array position fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{[statusLabel, plainLabel][(1 as const)](status)}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "a wrapped literal selector of the plain formatter's object field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <span>{({status: statusLabel, plain: plainLabel})[("plain" as const)](status)}</span>;',
    hits: ["outside-the-set status"],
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
    name: `${form} fails`,
    file: "features/consumer/Consumer.tsx",
    source: `import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; ${source}`,
    hits: ["outside-the-set status"],
  })),
  {
    name: "a shadowing formatter destructured from a literal spread is no status word hit",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status, statusLabel}) { const [label] = [...[statusLabel]]; return <span>{label(status)}</span>; }',
  },
  {
    name: "a deeper formatter write beside a destructured object's plain field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const base = {sub: {plain: plainLabel}}; base.sub.words = statusLabel; const {sub} = base; return <span>{sub.plain(status)}</span>; }',
    hits: ["outside-the-set status"],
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
    name: "an array rest spread of a plain nested formatter field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [, ...others] = [null, {plain: plainLabel, words: statusLabel}]; const fns = [...others]; return <span>{fns[0].plain(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words reach private span through a self-referencing formatter field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {label: statusLabel}; fns.self = fns; return <span>{fns.self.label(status)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "a self-referencing object's plain formatter field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const fns = {plain: plainLabel, words: statusLabel}; fns.self = fns; return <span>{fns.self.plain(status)}</span>; }',
    hits: ["outside-the-set status"],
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
    name: "an array rest selection of a plain nested formatter field fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {plainLabel} from "../shared/labels"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const [, ...others] = [{plain: plainLabel, words: statusLabel}, {plain: plainLabel, words: statusLabel}]; return <span>{others[0].plain(status)}</span>; }',
    hits: ["outside-the-set status"],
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
    name: "status words in a named tuple of selected local callbacks fail in a callback's return",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({statuses}: {statuses: IssueStatus[]}) { const callbacks = {label: (s: IssueStatus) => statusLabel(s)}; const args = [callbacks.label] as const; return <span>{statuses.map(...args)}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    noHit: "status words drawn",
  },
  {
    name: "status words in a tuple beside the plain callback a spread selects fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({statuses}: {statuses: IssueStatus[]}) { const callbacks = [(s: IssueStatus) => statusLabel(s), (_s: IssueStatus) => "plain"] as const; const args = [callbacks[1]] as const; return <span>{statuses.map(...args)}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words handed to a call with a nested displayed field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; record(box.shown, statusLabel(status)); return <span>{box.shown.text}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
  },
  {
    name: "status words handed to a call with a sibling of the displayed field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; record(box.other, statusLabel(status)); return <span>{box.shown.text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a nested HTML payload's metadata fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {html: {__html: "plain", metadata: statusLabel(status)}}; return <div dangerouslySetInnerHTML={box.html} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words beside an inline displayed field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export const Head = ({status}: {status: IssueStatus}) => <span>{({text: "plain", other: statusLabel(status)}).text}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a comma operand before the displayed one fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export const Head = ({status}: {status: IssueStatus}) => <span>{(statusLabel(status), "plain")}</span>;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in a selected array receiver fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {items: [statusLabel(status)]}; return <span>{box.items.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "status words in a literal in the initializer of box at features/consumer/Consumer.tsx:3",
  },
  {
    name: "status words handed to a call with a selected array receiver fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const box = {items: ["plain"]}; record(box.items, statusLabel(status)); return <span>{box.items.join(", ")}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
  },
  {
    name: "status words in a computed index fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {type IssueStatus, statusLabel} from "../project/board-model"; export function Head({status}: {status: IssueStatus}) { const key = statusLabel(status); const items: Record<string, string> = {plain: "plain"}; return <span>{items[key]}</span>; }',
    hits: ["outside-the-set status"],
  },
  ...[
    [
      "a generic component prop",
      "<Panel icon={<><>{statusLabel(status)}</></>} />",
      "status words through an unread render of <Panel>",
    ],
    [
      "an intrinsic children prop",
      "<span children={<>{statusLabel(status)}</>} />",
      "status words drawn in",
    ],
  ].map(([form, drawing, words]) => ({
    name: `status words in fragments in ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; export const Head = ({status}) => ${drawing};`,
    hits: ["outside-the-set status"],
    outputHas: words,
  })),
  {
    name: "status words in fragments inside a native option and a canonical mark fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const Head = ({status}) => <><select><option><>{statusLabel(status)}</></option></select><StatusPill><span><>{statusLabel(status)}</></span></StatusPill></>;',
    hits: ["outside-the-set status"],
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
    name: `status words handed to a call with a field drawn through ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {record, fmt} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const box = {text: "plain"}; record(box, statusLabel(status)); return ${drawing}; }`,
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
    noHit: "status words drawn",
  })),
  {
    name: "status words handed to a call with a composite's sibling field fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; record(box.other, statusLabel(status)); return <span>{box.shown.text || "-"}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words handed to a call beside an inline projection fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; record(box, statusLabel(status)); return <span>{({text: "plain", other: box.text}).text}</span>; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words handed to a call beside a previously copied primitive fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; const copied = box.text; record(box, statusLabel(status)); return <span>{copied}</span>; }',
    hits: ["outside-the-set status"],
  },
  ...[
    ["a whole displayed field", "<span>{box.items}</span>"],
    ["a displayed method receiver", '<span>{box.items.join(", ")}</span>'],
  ].map(([form, drawing]) => ({
    name: `status words written deeper into ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {items: ["plain"]}; box.items[0] = statusLabel(status); return ${drawing}; }`,
    hits: ["outside-the-set status"],
    outputHas: "status words in an assignment to box.items[0] at features/consumer/Consumer.tsx:3",
    noHit: "unread",
  })),
  {
    name: "status words in a deeper callable write beside a selected plain arrow fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}) { const base = {sub: {plain: () => "plain"}}; base.sub.words = () => statusLabel(status); const {sub} = base; return <span>{sub.plain()}</span>; }',
    hits: ["outside-the-set status"],
  },
  ...[
    ["a shared local-arrow choice DAG", "const f0 = () => statusLabel(status);"],
    [
      "every callable leaf of a shared choice DAG",
      'const plain = () => "plain"; const words = () => statusLabel(status); const f0 = flag ? plain : words;',
    ],
  ].map(([form, start]) => ({
    name: `status words in ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source:
      `import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { ${start} ` +
      Array.from(
        { length: 24 },
        (_, index) => `const f${index + 1} = flag ? f${index} : f${index};`
      ).join(" ") +
      " return <span>{f24()}</span>; }",
    hits: ["outside-the-set status"],
    outputHas:
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    noHit: "unread",
  })),
  {
    name: "status words in a callable leaf beside an alias cycle fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { let first; const second = flag ? first : () => statusLabel(status); first = flag ? second : second; return <span>{first()}</span>; }',
    hits: ["outside-the-set status"],
    outputHas:
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    noHit: "unread",
  },
  {
    name: "a plain callable alias cycle with no status words passes",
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
    name: `status words handed to a call with ${form} fail`,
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
    name: `status words handed to a call with ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { ${binding} record(${payload}, statusLabel(status)); return <div dangerouslySetInnerHTML={${payload}} />; }`,
    hits: ["outside-the-set status"],
    outputHas: "through an unread call of record",
    noHit: "status words drawn",
  })),
  {
    name: "status words handed to a call with an HTML metadata receiver fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const parts = [{text: "plain"}]; record(parts[0], statusLabel(status)); return <div dangerouslySetInnerHTML={{__html: "plain", metadata: parts.map(p => p.text).join("")}} />; }',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words handed to a call with the metadata of nested HTML content fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {html: {__html: "plain", metadata: {text: "plain"}}}; record(box.html.metadata, statusLabel(status)); return <div dangerouslySetInnerHTML={box.html} />; }',
    hits: ["outside-the-set status"],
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
    name: `status words handed to a call with a field drawn through the displayed return of ${form} fail`,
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
    name: `status words handed to a call beside a primitive copied from ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {useMemo} from "react"; import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {text: "plain"}; ${binding} const copied = ${value}; record(box, statusLabel(status)); return <span>{copied}</span>; }`,
    hits: ["outside-the-set status"],
  })),
  {
    name: "status words handed to a call with a displayed function return's sibling fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {record} from "../shared/record"; import {statusLabel} from "../project/board-model"; export function Head({status}) { const box = {shown: {text: "plain"}, other: {text: "plain"}}; function read() { return box.shown.text; } record(box.other, statusLabel(status)); return <span>{read()}</span>; }',
    hits: ["outside-the-set status"],
  },
  ...[
    [
      "a selected local arrow",
      "[() => statusLabel(status)]",
      "a24[0]()",
      "?",
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    ],
    [
      "a selected words function",
      "[statusLabel]",
      "a24[0](status)",
      "?",
      "status words in a literal in the initializer of a0 at features/consumer/Consumer.tsx:3",
    ],
    [
      "a selected displayed value",
      "[statusLabel(status)]",
      "a24[0]",
      "?",
      "status words in a literal in the initializer of a0 at features/consumer/Consumer.tsx:3",
    ],
    [
      "a late selected callable leaf",
      'flag ? [() => "plain"] : [() => statusLabel(status)]',
      "a24[0]()",
      "?",
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    ],
    [
      "a nullish selected local arrow",
      "[() => statusLabel(status)]",
      "a24[0]()",
      "??",
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    ],
    [
      "a logical selected displayed value",
      "[statusLabel(status)]",
      "a24[0]",
      "||",
      "status words in a literal in the initializer of a0 at features/consumer/Consumer.tsx:3",
    ],
  ].map(([form, start, drawing, operator, words]) => ({
    name: `status words in a shared container DAG with ${form} fail`,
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
    outputHas: words,
    noHit: "unread",
  })),
  {
    name: "status words in a selected DAG reached through different ancestor routes fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const a0 = [() => "plain"]; const a1 = [() => statusLabel(status)]; ' +
      Array.from(
        { length: 23 },
        (_, index) => `const a${index + 2} = flag ? a${index + 1} : a${index};`
      ).join(" ") +
      " return <span>{a24[0]()}</span>; }",
    hits: ["outside-the-set status"],
    outputHas:
      "status words in the return of an arrow function at features/consumer/Consumer.tsx:3",
    noHit: "unread",
  },
  ...[
    ["a callable", '[() => statusLabel(status), () => "plain"]', "a24[1]()"],
    ["a displayed value", '[statusLabel(status), "plain"]', "a24[1]"],
  ].map(([form, start, drawing]) => ({
    name: `status words beside the plain field of a shared selected DAG for ${form} fail`,
    file: "features/consumer/Consumer.tsx",
    source:
      `import {statusLabel} from "../project/board-model"; export function Head({status, flag}) { const a0 = ${start}; ` +
      Array.from(
        { length: 24 },
        (_, index) => `const a${index + 1} = flag ? a${index} : a${index};`
      ).join(" ") +
      ` return <span>{${drawing}}</span>; }`,
    hits: ["outside-the-set status"],
  })),
  // The local positions whose result carries no words: an operand of a comparison, `in` or
  // `instanceof`, the operand of `!`, `typeof` or `void`, and a whole expression statement. Each
  // accepts its source alone; the same file drawing the words in a <span> still fails there.
  ...[
    [
      "an operand of an equality",
      'export const Head = ({status, query}) => <span>{query == statusLabel(status) ? "match" : "other"}</span>;',
    ],
    [
      "an operand of an ordering",
      'export const Head = ({status, query}) => <span>{statusLabel(status) < query ? "before" : "after"}</span>;',
    ],
    [
      "an operand of in",
      'export const Head = ({status, counts}) => <span>{statusLabel(status) in counts ? "counted" : "new"}</span>;',
    ],
    [
      "an operand of instanceof",
      'export const Head = () => <span>{statusLabel instanceof Function ? "ready" : "missing"}</span>;',
    ],
    [
      "the operand of !",
      'export const Head = ({status}) => <span>{!statusLabel(status) ? "blank" : "named"}</span>;',
    ],
    [
      "the operand of typeof",
      'export const Head = () => <span>{typeof statusLabel === "function" ? "ready" : "missing"}</span>;',
    ],
    [
      "the operand of void",
      "export const Head = ({status}) => <span>{void statusLabel(status)}plain</span>;",
    ],
    [
      "a whole expression statement",
      "export function Head({status}) { statusLabel(status); return <span>plain</span>; }",
    ],
  ].flatMap(([form, source]) => [
    {
      name: `status words as ${form} pass`,
      file: "features/consumer/Consumer.tsx",
      source: `import {statusLabel} from "../project/board-model"; ${source}`,
    },
    {
      name: `status words as ${form} beside the words drawn in a span fail`,
      file: "features/consumer/Consumer.tsx",
      source: `import {statusLabel} from "../project/board-model"; ${source} export const Shown = ({status}) => <span>{statusLabel(status)}</span>;`,
      hits: ["outside-the-set status"],
      outputHas: "outside-the-set status: status words drawn in <span>",
      noHit: "status words in ",
    },
  ]),
  // A choice-label callback stands accepted only where every other prop and child of its element
  // is a value the rule resolves locally; a function there, written at the element or reached
  // through a field, makes it a hit.
  {
    name: "a choice-label function beside a field function that calls its own parameter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; const handlers = {pick: (f: (s: string) => string) => f("todo")}; export function Pick() { return <MultiSelect label="Status" onPick={handlers.pick} optionLabel={statusText} />; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words through an unread render of <MultiSelect>",
  },
  {
    name: "a choice-label function beside a parameterless function returning a field function that calls its own parameter fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; const handlers = {pick: (f: (s: string) => string) => f("todo")}; export function Pick() { return <MultiSelect label="Status" onOpenChange={() => handlers.pick} optionLabel={statusText} />; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words through an unread render of <MultiSelect>",
  },
  {
    name: "a choice-label function whose element's other props and children are all resolved values passes",
    file: "features/consumer/Consumer.tsx",
    source: `import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; const empty = "No status matches that."; export function Pick() { return <MultiSelect emptyMessage={empty} label="Status" mode="single" open={1 > 2} optionLabel={statusText} searchLabel={\`Search \${empty}\`} size={2 * 4}>Status</MultiSelect>; }`,
  },
  {
    name: "a choice-label function beside one const read twice in a template passes",
    file: "features/consumer/Consumer.tsx",
    source: `import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; const noun = "status"; export function Pick() { return <MultiSelect label={\`\${noun} \${noun}\`} optionLabel={statusText} />; }`,
  },
  {
    name: "status words an exported const holds fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const todoWord = statusLabel("todo");',
    hits: ["outside-the-set status"],
  },
  {
    name: "a status words function an exported const holds fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const wordsOf = statusLabel;',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words a const exposes through a local export specifier fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; const todoWord = statusLabel("todo"); export {todoWord};',
    hits: ["outside-the-set status"],
  },
  {
    name: "a status words function exposed through an unaliased export specifier fails",
    file: "features/consumer/Consumer.tsx",
    source: 'import {statusLabel} from "../project/board-model"; export {statusLabel};',
    hits: ["outside-the-set status"],
  },
  {
    name: "status words in an element whose let-held tag is set to the status mark and then reassigned fail",
    file: "features/consumer/Consumer.tsx",
    source:
      'import type {ElementType} from "react"; import {StatusPill} from "../../components/list/status"; import {statusLabel} from "../project/board-model"; export function Head({status, plain}: {status: string; plain: boolean}) { let Mark: ElementType = StatusPill; if (plain) Mark = "span"; return <Mark>{statusLabel(status)}</Mark>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <Mark>",
  },
  {
    name: "status words in an element whose const-held tag is the status mark pass",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {statusLabel} from "../project/board-model"; export function Head({status}: {status: string}) { const Mark = StatusPill; return <Mark>{statusLabel(status)}</Mark>; }',
  },
  {
    name: "a words const with only a type query and a status mark use passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {statusLabel} from "../project/board-model"; export function Head({status}: {status: string}) { const words = statusLabel(status); type Label = typeof words; return <StatusPill>{words}</StatusPill>; }',
  },
  {
    name: "a words const passed only to the status mark passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {StatusPill} from "../../components/list/status"; import {statusLabel} from "../project/board-model"; export function Head({status}: {status: string}) { const words = statusLabel(status); return <StatusPill>{words}</StatusPill>; }',
  },
  // Modules the status-word rule does not read take an exported const, so each form of its export
  // refuses the words it holds, even where every reference of it in the file stands accepted.
  ...[
    ["a renaming export clause", "export {w as todoWord};"],
    ["a default export", "export default w;"],
  ].map(([form, exported]) => ({
    name: `status words a const holds that ${form} names fail`,
    file: "features/consumer/Consumer.tsx",
    source: `import {statusLabel} from "../project/board-model"; const w = statusLabel("todo"); ${exported}`,
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in an export at features/consumer/Consumer.tsx:3",
  })),
  {
    name: "status words an exported const holds fail where its one reference is drawn in the status mark",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export const todoWord = statusLabel("todo"); export const Head = () => <StatusPill>{todoWord}</StatusPill>;',
    hits: ["outside-the-set status"],
    outputHas:
      "outside-the-set status: status words in the exported const todoWord at features/consumer/Consumer.tsx:3",
  },
  // A tag held in a `let` can be written again, so its element is no imported component a
  // choice-label callback may stand at; the same tag held in a `const` is one.
  {
    name: "a choice-label function at a let-held imported component that is reassigned to a local one fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import type {ElementType} from "react"; import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; function Local({optionLabel}: {optionLabel: (status: string) => string}) { return <span>{optionLabel("todo")}</span>; } export function StatusPick({plain}: {plain: boolean}) { let Pick: ElementType = MultiSelect; if (plain) Pick = Local; return <Pick label="Status" optionLabel={statusText} />; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words through an unread render of <Pick>",
  },
  {
    name: "a choice-label function at a const-held imported component passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; export function StatusPick() { const Pick = MultiSelect; return <Pick label="Status" optionLabel={statusText} />; }',
  },
  {
    name: "a choice-label function beside two const aliases of one const in a template passes",
    file: "features/consumer/Consumer.tsx",
    source: `import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; const noun = "status"; const first = noun; const second = noun; export function Pick() { return <MultiSelect label={\`\${first} \${second}\`} optionLabel={statusText} />; }`,
  },
  {
    name: "a choice-label function beside a template that reads one const twice and a const holding a function fails",
    file: "features/consumer/Consumer.tsx",
    source: `import {MultiSelect} from "../../components/MultiSelect"; import {statusText} from "../project/board-model"; const noun = "status"; const verb = () => "Pick"; export function Pick() { return <MultiSelect label={\`\${noun} \${verb} \${noun}\`} optionLabel={statusText} />; }`,
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words through an unread render of <MultiSelect>",
  },
  {
    name: "a words const with only a qualified type query and a status mark use passes",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}: {status: string}) { const words = statusLabel(status); type Width = typeof words.length; return <StatusPill>{words}</StatusPill>; }',
  },
  {
    name: "a words const with a type query and a private span use fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; export function Head({status}: {status: string}) { const words = statusLabel(status); type Label = typeof words; return <><StatusPill>{words}</StatusPill><span>{words}</span></>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
  // A type query names a words function but consumes no runtime value, also through a qualified
  // name, so it is no source; a runtime use beside it still is.
  {
    name: "a words function in a qualified type query is no source",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; type Name = typeof statusLabel.name; export const wordsName: Name = "statusLabel";',
  },
  {
    name: "a words function in a qualified type query beside a private span use fails",
    file: "features/consumer/Consumer.tsx",
    source:
      'import {statusLabel} from "../project/board-model"; type Name = typeof statusLabel.name; export function Head({status}: {status: string}) { return <span title={"" as Name}>{statusLabel(status)}</span>; }',
    hits: ["outside-the-set status"],
    outputHas: "outside-the-set status: status words drawn in <span>",
  },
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

for (const [name, declaration, refused] of [
  ["a choice-label function beside a global undefined prop passes", "", false],
  [
    "a choice-label function beside shadowed undefined holding a function fails",
    "const undefined = (label: string) => label;",
    true,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      built.files["features/consumer/Choice.tsx"] =
        'export function Choice(p: {labelOf: (status: "todo") => string; onPick?: (label: string) => string}) { const label = p.labelOf("todo"); return <span>{p.onPick ? p.onPick(label) : label}</span>; }';
      built.files["features/consumer/Consumer.tsx"] +=
        `import {Choice} from "./Choice"; import {statusLabel} from "../project/board-model"; export function Head() { ${declaration} return <Choice labelOf={statusLabel} onPick={undefined}/>; }\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words through an unread render of <Choice>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

for (const [name, declaration, refused] of [
  [
    "status words in a mark destructured from the real require pass",
    'const {StatusPill: Mark} = require("../../components/list/status");',
    false,
  ],
  [
    "status words in a mark destructured from a shadowed require fail",
    'function require(_path: string) { return {StatusPill: "span" as const}; } const {StatusPill: Mark} = require("../../components/list/status");',
    true,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      built.files["features/consumer/Consumer.tsx"] +=
        `import {statusLabel} from "../project/board-model"; ${declaration} export const Head = () => <Mark>{statusLabel("todo")}</Mark>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words drawn in <Mark>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

for (const [name, barrel] of [
  [
    "status words through a barrel's direct re-export fail",
    'export {statusLabel as words} from "../project/board-model";',
  ],
  [
    "status words through a barrel's local export of an import fail",
    'import {statusLabel as words} from "../project/board-model"; export {words};',
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      built.files["features/consumer/words.ts"] = barrel;
      built.files["features/consumer/Consumer.tsx"] +=
        'import {words as label} from "./words"; export const Head = () => <span>{label("todo")}</span>;\n';
      const result = await census(treeOf(built));
      expect(result.code, result.output).toBe(1);
      expect(result.hits, result.output).toEqual([
        expect.stringMatching(
          /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
        ),
      ]);
    },
    rowLimit("short")
  );

// A barrel that exports a declaration holding the words function hands the function on as an
// `export {name}` of that declaration does; an exported function that reads no words is no source.
for (const [name, barrel, refused] of [
  [
    "status words through a barrel's exported const alias fail",
    'import {statusLabel} from "../project/board-model"; export const words = statusLabel;',
    true,
  ],
  [
    "status words through a barrel's exported const of a namespace field fail",
    'import * as model from "../project/board-model"; export const words = model.statusLabel;',
    true,
  ],
  [
    "status words through a barrel's exported const destructured from a namespace fail",
    'import * as model from "../project/board-model"; export const {statusLabel: words} = model;',
    true,
  ],
  [
    "status words through a barrel's exported let alias fail",
    'import {statusLabel} from "../project/board-model"; export let words = statusLabel;',
    true,
  ],
  [
    "plain words through a barrel's exported const of an unrelated function pass",
    'export const words = (_status: string) => "plain";',
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      built.files["features/consumer/words.ts"] = barrel;
      built.files["features/consumer/Consumer.tsx"] +=
        'import {words as label} from "./words"; export const Head = () => <span>{label("todo")}</span>;\n';
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// A file of a declared view (its entry file or a member file of the view) that draws in a private
// element what a helper outside the inventory makes of the words function fails; the same value
// drawn in the status mark passes.
for (const [name, where, refused] of [
  ["status words a helper makes, drawn privately by a view's entry file, fail", "board", true],
  [
    "status words a helper makes, drawn in the status mark by a view's entry file, pass",
    "board",
    false,
  ],
  ["status words a helper makes, drawn privately by a member file of a view, fail", "rail", true],
  [
    "status words a helper makes, drawn in the status mark by a member file of a view, pass",
    "rail",
    false,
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
      built.files["features/project/words.ts"] =
        'import { statusLabel } from "./board-model";\nexport function words(status: string) { return statusLabel(status as never); }\n';
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const tag = refused ? "span" : "StatusPill";
      const drawn = `<${tag}>{label(column.status)}</${tag}>`;
      const taken =
        'import { StatusPill } from "../../components/list/status";\nimport { words as label } from "./words";\n';
      built.files[rail] =
        `${imports(built.table, rail, ["status"])}${taken}` +
        (where === "rail"
          ? `export const CollapsedColumn = ({ column }) => ${drawn};\n`
          : "export const CollapsedColumn = () => null;\n");
      built.files[board] =
        `${imports(built.table, board, others)}${taken}` +
        'import { CollapsedColumn } from "./CollapsedColumn";\nimport { statusLabel } from "./board-model";\n' +
        (where === "board"
          ? `export const ColumnHead = ({ column }) => <header>${drawn}<CollapsedColumn/></header>;\n`
          : "export const ColumnHead = ({ column }) => <header><StatusPill>{statusLabel(column.status)}</StatusPill><CollapsedColumn/></header>;\n");
      const result = await census(treeOf(built));
      if (refused) {
        const stem = where === "board" ? "IssueBoard" : "CollapsedColumn";
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            new RegExp(`^hit features/project/${stem}\\.tsx:\\d+: outside-the-set status: `)
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

for (const [name, exported, refused] of [
  ["status words from an imported overloaded helper drawn privately fail", true, true],
  ["status words from an imported overloaded helper drawn in the status mark pass", true, false],
  [
    "status words from a local overload called by an imported helper drawn privately fail",
    false,
    true,
  ],
  [
    "status words from a local overload called by an imported helper drawn in the status mark pass",
    false,
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        'import { statusLabel } from "./board-model";\n' +
        (exported
          ? 'export function words(status: "todo"): string;\nexport function words(status: string): string;\nexport function words(status: string) { return statusLabel(status as never); }\n'
          : 'function localWords(status: "todo"): string;\nfunction localWords(status: string): string;\nfunction localWords(status: string) { return statusLabel(status as never); }\nexport function words(status: string) { return localWords(status); }\n');
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const tag = refused ? "span" : "StatusPill";
      built.files[board] =
        imports(built.table, board, others) +
        'import { StatusPill } from "../../components/list/status";\nimport { words as label } from "./words";\n' +
        `export const ColumnHead = ({ column }) => <${tag}>{label(column.status)}</${tag}>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// A helper's returns carry status words wherever a words source in them stands outside the
// accepted positions, as the same source written in the view itself hits; a helper that only
// compares status words returns none.
for (const [name, body, refused] of [
  [
    "status words a helper returns through a method call on them, drawn privately by a view, fail",
    "return statusLabel(status as never).trim();",
    true,
  ],
  [
    "status words a helper returns through a formatter call, drawn privately by a view, fail",
    "return shout(statusLabel(status as never));",
    true,
  ],
  [
    "status words a helper returns through String(), drawn privately by a view, fail",
    "return String(statusLabel(status as never));",
    true,
  ],
  [
    "status words a helper returns through an array join, drawn privately by a view, fail",
    'return [statusLabel(status as never)].join(", ");',
    true,
  ],
  [
    "status words a helper returns through a let, drawn privately by a view, fail",
    "let shown = statusLabel(status as never); return shown;",
    true,
  ],
  [
    "plain words a helper returns after comparing status words, drawn by a view, pass",
    'return statusLabel(status as never) === "Done" ? "closed" : "open";',
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        'import { statusLabel } from "./board-model";\n' +
        "const shout = (text: string) => text.toUpperCase();\n" +
        `export function words(status: string) { ${body} }\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      built.files[board] =
        imports(built.table, board, others) +
        'import { StatusPill } from "../../components/list/status";\nimport { words as label } from "./words";\n' +
        "export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{label(column.status)}</span></header>;\n";
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// Nested callback and returned-callable bodies use the same positions as the selected helper.
for (const [name, body, call, refused] of [
  [
    "a helper's uncalled nested function containing status words, drawn privately by a view, fails",
    'function nested(s: string) { return statusLabel(s as never); } return "plain";',
    "label(column.status)",
    true,
  ],
  [
    "a helper's uncalled nested function comparing status words, drawn by a view, passes",
    'function nested(s: string) { return statusLabel(s as never) === "Done" ? "closed" : "open"; } return "plain";',
    "label(column.status)",
    false,
  ],
  [
    "a helper's uncalled nested object method containing status words, drawn privately by a view, fails",
    'const nested = { words(s: string) { return statusLabel(s as never); } }; return "plain";',
    "label(column.status)",
    true,
  ],
  [
    "a helper's uncalled nested object method comparing status words, drawn by a view, passes",
    'const nested = { words(s: string) { return statusLabel(s as never) === "Done" ? "closed" : "open"; } }; return "plain";',
    "label(column.status)",
    false,
  ],
  [
    "status words in a helper's nested object accessor, drawn privately by a view, fail",
    "const nested = { get words() { return statusLabel(status as never); } }; return nested.words;",
    "label(column.status)",
    true,
  ],
  [
    "a helper's nested object accessor comparing status words, drawn by a view, passes",
    'const nested = { get words() { return statusLabel(status as never) === "Done" ? "closed" : "open"; } }; return nested.words;',
    "label(column.status)",
    false,
  ],
  [
    "nested class bodies do not make a plain helper's private drawing a status source",
    'class Hidden { words() { return statusLabel(status as never); } } const HiddenExpression = class { static words() { return statusLabel(status as never); } }; return "plain";',
    "label(column.status)",
    false,
  ],
  [
    "status words in a helper's nested arrow callback, drawn privately by a view, fail",
    'return [status].map(s => statusLabel(s as never)).join(", ");',
    "label(column.status)",
    true,
  ],
  [
    "status words in a helper's nested function-expression callback, drawn privately by a view, fail",
    'return [status].map(function(s) { return statusLabel(s as never); }).join(", ");',
    "label(column.status)",
    true,
  ],
  [
    "a helper's nested arrow callback comparing status words, drawn by a view, passes",
    'return [status].map(s => statusLabel(s as never) === "Done" ? "closed" : "open").join(", ");',
    "label(column.status)",
    false,
  ],
  [
    "a helper's nested function-expression callback comparing status words, drawn by a view, passes",
    'return [status].map(function(s) { return statusLabel(s as never) === "Done" ? "closed" : "open"; }).join(", ");',
    "label(column.status)",
    false,
  ],
  [
    "status words in an arrow callable a helper returns, drawn privately by a view, fail",
    "return (s: string) => statusLabel(s as never);",
    "label(column.status)(column.status)",
    true,
  ],
  [
    "status words in a function-expression callable a helper returns, drawn privately by a view, fail",
    "return function(s: string) { return statusLabel(s as never); };",
    "label(column.status)(column.status)",
    true,
  ],
  [
    "an arrow callable a helper returns comparing status words, drawn by a view, passes",
    'return (s: string) => statusLabel(s as never) === "Done" ? "closed" : "open";',
    "label(column.status)(column.status)",
    false,
  ],
  [
    "a function-expression callable a helper returns comparing status words, drawn by a view, passes",
    'return function(s: string) { return statusLabel(s as never) === "Done" ? "closed" : "open"; };',
    "label(column.status)(column.status)",
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        `import { statusLabel } from "./board-model";\nexport function words(status: string) { ${body} }\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      built.files[board] =
        imports(built.table, board, others) +
        'import { StatusPill } from "../../components/list/status";\nimport { words as label } from "./words";\n' +
        `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{${call}}</span></header>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status:/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// A helper a declared view calls is a source wherever its body uses status words outside the
// accepted positions: a method of an exported `const` object literal or a static method of an
// exported class is read as the body the name selects, and a body that returns plain text after
// such a use is still a source. The same calls drawn in the status mark pass.
for (const [name, helper, call, refused] of [
  [
    "status words an exported object's method returns, drawn privately by a view, fail",
    "export const h = { words(status: string) { return statusLabel(status as never); } };",
    "h.words(column.status)",
    true,
  ],
  [
    "status words an exported object's method returns, drawn in the status mark by a view, pass",
    "export const h = { words(status: string) { return statusLabel(status as never); } };",
    "h.words(column.status)",
    false,
  ],
  [
    "status words an exported class's static method returns, drawn privately by a view, fail",
    "export class H { static words(status: string) { return statusLabel(status as never); } }",
    "H.words(column.status)",
    true,
  ],
  [
    "status words an exported class's static method returns, drawn in the status mark by a view, pass",
    "export class H { static words(status: string) { return statusLabel(status as never); } }",
    "H.words(column.status)",
    false,
  ],
  [
    "a helper that uses status words outside the accepted positions and returns plain text, drawn privately by a view, fails",
    'const seen: string[] = [];\nexport function words(status: string) { seen.push(statusLabel(status as never)); return "plain"; }',
    "words(column.status)",
    true,
  ],
  [
    "status words an exported object's arrow property returns, drawn privately by a view, fail",
    "export const h = { words: (status: string) => statusLabel(status as never) };",
    "h.words(column.status)",
    true,
  ],
  [
    "status words an exported object's arrow property returns, drawn in the status mark by a view, pass",
    "export const h = { words: (status: string) => statusLabel(status as never) };",
    "h.words(column.status)",
    false,
  ],
  [
    "status words an exported object's function property returns, drawn privately by a view, fail",
    "export const h = { words: function(status: string) { return statusLabel(status as never); } };",
    "h.words(column.status)",
    true,
  ],
  [
    "status words an exported object's function property returns, drawn in the status mark by a view, pass",
    "export const h = { words: function(status: string) { return statusLabel(status as never); } };",
    "h.words(column.status)",
    false,
  ],
  [
    "status words an exported class's static arrow field returns, drawn privately by a view, fail",
    "export class H { static words = (status: string) => statusLabel(status as never); }",
    "H.words(column.status)",
    true,
  ],
  [
    "status words an exported class's static arrow field returns, drawn in the status mark by a view, pass",
    "export class H { static words = (status: string) => statusLabel(status as never); }",
    "H.words(column.status)",
    false,
  ],
  [
    "status words an exported class's static function field returns, drawn privately by a view, fail",
    "export class H { static words = function(status: string) { return statusLabel(status as never); }; }",
    "H.words(column.status)",
    true,
  ],
  [
    "status words an exported class's static function field returns, drawn in the status mark by a view, pass",
    "export class H { static words = function(status: string) { return statusLabel(status as never); }; }",
    "H.words(column.status)",
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        `import { statusLabel } from "./board-model";\n${helper}\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const tag = refused ? "span" : "StatusPill";
      const taken = call.slice(0, call.search(/[.(]/));
      built.files[board] =
        imports(built.table, board, others) +
        `import { StatusPill } from "../../components/list/status";\nimport { ${taken} } from "./words";\n` +
        `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><${tag}>{${call}}</${tag}></header>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// Only the selected written method is read, not a sibling that makes status words.
for (const [name, helper, call, taken] of [
  [
    "plain text from the selected method of an exported object with a status-words sibling passes",
    'export const h = { words(status: string) { return statusLabel(status as never); }, plain() { return "plain"; } };',
    "h.plain()",
    "h",
  ],
  [
    "plain text from the selected static method of an exported class with a status-words sibling passes",
    'export class H { static words(status: string) { return statusLabel(status as never); } static plain() { return "plain"; } }',
    "H.plain()",
    "H",
  ],
  [
    "plain text from the selected function property of an exported object with a status-words sibling passes",
    'export const h = { words: (status: string) => statusLabel(status as never), plain: function() { return "plain"; } };',
    "h.plain()",
    "h",
  ],
  [
    "plain text from the selected static arrow field of an exported class with a status-words sibling passes",
    'export class H { static words = function(status: string) { return statusLabel(status as never); }; static plain = () => "plain"; }',
    "H.plain()",
    "H",
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        `import { statusLabel } from "./board-model";\n${helper}\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      built.files[board] =
        imports(built.table, board, others) +
        `import { StatusPill } from "../../components/list/status";\nimport { ${taken} } from "./words";\n` +
        `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{${call}}</span></header>;\n`;
      const result = await census(treeOf(built));
      expect(result.hits, result.output).toEqual([]);
      expect(result.code, result.output).toBe(0);
    },
    rowLimit("short")
  );

// A rendered component outside the inventory is selected like any other imported helper.
for (const [name, tag, refused] of [
  ["an imported component drawing status words privately, rendered by a view, fails", "span", true],
  [
    "an imported component drawing status words in the canonical mark, rendered by a view, passes",
    "StatusPill",
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/Caption.tsx"] =
        'import { statusLabel } from "./board-model";\n' +
        'import { StatusPill } from "../../components/list/status";\n' +
        `export function Caption({status}) { return <${tag}>{statusLabel(status)}</${tag}>; }\n`;
      built.files[board] +=
        'import { Caption } from "./Caption";\nexport const ColumnHead = ({ column }) => <Caption status={column.status}/>;\n';
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status:/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// A member a declared view selects by name holds a function through an immutable lexical name as
// it does through a written initializer: a shorthand property, a named initializer, the words
// function itself, a static field naming a function and a nested object's method are read like
// the methods above. A member naming a function that reads no words passes.
for (const [name, helper, call, refused] of [
  [
    "status words an exported object's shorthand function returns, drawn privately by a view, fail",
    "function words(status: string) { return statusLabel(status as never); }\nexport const h = { words };",
    "h.words(column.status)",
    true,
  ],
  [
    "status words an exported object's named function initializer returns, drawn privately by a view, fail",
    "const wordsFn = (status: string) => statusLabel(status as never);\nexport const h = { words: wordsFn };",
    "h.words(column.status)",
    true,
  ],
  [
    "status words an exported object's field holding the words function draws, drawn privately by a view, fail",
    "export const h = { words: statusLabel };",
    "h.words(column.status as never)",
    true,
  ],
  [
    "status words an exported class's static field naming a function returns, drawn privately by a view, fail",
    "const wordsFn = (status: string) => statusLabel(status as never);\nexport class H { static words = wordsFn; }",
    "H.words(column.status)",
    true,
  ],
  [
    "status words a nested object's method returns, drawn privately by a view, fail",
    "export const h = { labels: { words(status: string) { return statusLabel(status as never); } } };",
    "h.labels.words(column.status)",
    true,
  ],
  [
    "plain words an exported object's named function initializer returns, drawn by a view, pass",
    'const wordsFn = (status: string) => (status ? "set" : "unset");\nexport const h = { words: wordsFn };',
    "h.words(column.status)",
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        `import { statusLabel } from "./board-model";\n${helper}\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const taken = call.slice(0, call.search(/[.(]/));
      built.files[board] =
        imports(built.table, board, others) +
        `import { StatusPill } from "../../components/list/status";\nimport { ${taken} } from "./words";\n` +
        `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{${call}}</span></header>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// A generator or async helper the source fixes by name is read like any other: a `yield` or
// `await` of status words stands in no accepted position. A generator that yields plain text
// passes.
for (const [name, helper, call, refused] of [
  [
    "status words a generator helper yields, drawn privately by a view, fail",
    "export function* words(status: string) { yield statusLabel(status as never); }",
    "[...words(column.status)]",
    true,
  ],
  [
    "status words an exported object's generator method yields, drawn privately by a view, fail",
    "export const h = { *words(status: string) { yield statusLabel(status as never); } };",
    "[...h.words(column.status)]",
    true,
  ],
  [
    "status words an async helper returns, drawn privately by a view, fail",
    "export async function words(status: string) { return statusLabel(status as never); }",
    "words(column.status)",
    true,
  ],
  [
    "status words an exported object's async method returns, drawn privately by a view, fail",
    "export const h = { async words(status: string) { return statusLabel(status as never); } };",
    "h.words(column.status)",
    true,
  ],
  [
    "status words an exported class's async static method returns, drawn privately by a view, fail",
    "export class H { static async words(status: string) { return statusLabel(status as never); } }",
    "H.words(column.status)",
    true,
  ],
  [
    "plain words a generator helper yields, drawn by a view, pass",
    'export function* words(status: string) { yield status ? "set" : "unset"; }',
    "[...words(column.status)]",
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        `import { statusLabel } from "./board-model";\n${helper}\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const callee = call.replace(/^\[\.\.\./, "");
      const taken = callee.slice(0, callee.search(/[.(]/));
      built.files[board] =
        imports(built.table, board, others) +
        `import { StatusPill } from "../../components/list/status";\nimport { ${taken} } from "./words";\n` +
        `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{${call}}</span></header>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// Export routing must keep a selected field, rather than substituting its imported container.
for (const [route, words, barrel, binding, call] of [
  [
    "a named const re-export",
    "export const w = h.nested.words;",
    "",
    'import { w } from "./words";',
    "w(column.status)",
  ],
  [
    "a default field export",
    "export default h.nested.words;",
    "",
    'import w from "./words";',
    "w(column.status)",
  ],
  [
    "a renamed barrel beside an export cycle",
    "export const w = h.nested.words;",
    'export * from "./cycle"; export { w as label } from "./words";',
    'import { label as w } from "./barrel";',
    "w(column.status)",
  ],
  [
    "a namespace barrel",
    "export const w = h.nested.words;",
    'export * as labels from "./words";',
    'import * as root from "./barrel";',
    "root.labels.w(column.status)",
  ],
  [
    "a destructured default through a barrel",
    "const { nested: { words: local } } = h; export default local;",
    'export { default as w } from "./words";',
    'import { w } from "./barrel";',
    "w(column.status)",
  ],
  [
    "a namespace stored in a fixed field",
    'import * as model from "./other"; const outer = { m: model }; export const w = outer.m.h.nested.words;',
    "",
    'import { w } from "./words";',
    "w(column.status)",
  ],
] as const)
  for (const [kind, member, refused] of [
    ["helper", "(status: string) => statusLabel(status as never)", true],
    ["words-function identity", "statusLabel", true],
    ["plain selected sibling", '(_status: string) => "plain"', false],
  ] as const)
    test(
      `fixed-name ${kind} through ${route} ${refused ? "fails" : "passes"}`,
      async () => {
        const built = fixture();
        const board = "features/project/IssueBoard.tsx";
        built.table.inventory = [{ file: board, parts: ["status"] }];
        built.files["features/project/other.ts"] =
          'import { statusLabel } from "./board-model";\n' +
          `export const h = { nested: { words: ${member} }, sibling: (status: string) => statusLabel(status as never) };\n`;
        built.files["features/project/words.ts"] = `import { h } from "./other";\n${words}\n`;
        built.files["features/project/barrel.ts"] = barrel;
        built.files["features/project/cycle.ts"] = 'export * from "./barrel";';
        const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
        built.files[board] =
          imports(built.table, board, others) +
          `import { StatusPill } from "../../components/list/status";\n${binding}\n` +
          `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{${call}}</span></header>;\n`;
        const result = await census(treeOf(built));
        if (refused) {
          expect(result.code, result.output).toBe(1);
          expect(result.hits, result.output).toEqual([
            expect.stringMatching(
              /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
            ),
          ]);
        } else {
          expect(result.hits, result.output).toEqual([]);
          expect(result.code, result.output).toBe(0);
        }
      },
      rowLimit("short")
    );

// Fixed selection respects the declaration that wins, not a source in an earlier sibling.
for (const [name, helper, call, refused] of [
  [
    "fixed-name namespace field keeps the words function's identity",
    'import * as model from "./board-model"; export const h = { m: model };',
    "h.m.statusLabel(column.status)",
    true,
  ],
  [
    "fixed-name empty string key selects an object helper",
    'export const h = { "": (status: string) => statusLabel(status as never) };',
    'h[""](column.status)',
    true,
  ],
  [
    "fixed-name empty string key destructuring selects a helper",
    'const h = { "": (status: string) => statusLabel(status as never) }; export const { "": w } = h;',
    "w(column.status)",
    true,
  ],
  [
    "fixed-name empty string key selects a plain sibling",
    'export const h = { words: statusLabel, "": (_status: string) => "plain" };',
    'h[""](column.status)',
    false,
  ],
  [
    "fixed-name const object destructuring selects a helper",
    "const h = { words(status: string) { return statusLabel(status as never); } }; export const { words } = h;",
    "words(column.status)",
    true,
  ],
  [
    "fixed-name renamed const destructuring selects a helper",
    "const h = { words(status: string) { return statusLabel(status as never); } }; export const { words: w } = h;",
    "w(column.status)",
    true,
  ],
  [
    "fixed-name string-literal destructuring keeps words identity",
    'const h = { words: statusLabel }; export const { ["words"]: w } = h;',
    "w(column.status)",
    true,
  ],
  [
    "fixed-name nested const destructuring selects a helper",
    "const h = { labels: { words(status: string) { return statusLabel(status as never); } } }; export const { labels: { words: w } } = h;",
    "w(column.status)",
    true,
  ],
  [
    "fixed-name destructuring selects a plain sibling",
    'const h = { words: statusLabel, plain() { return "plain"; } }; export const { "plain": w } = h;',
    "w(column.status)",
    false,
  ],
  [
    "fixed-name local destructuring in a helper follows the selected call",
    "const h = { words(status: string) { return statusLabel(status as never); } }; export function words(status: string) { const { words: w } = h; return w(status); }",
    "words(column.status)",
    true,
  ],
  [
    "fixed-name object field in a selected helper keeps words identity",
    "const h = { words: statusLabel }; export function words(status: string) { return h.words(status as never); }",
    "words(column.status)",
    true,
  ],
  [
    "fixed-name destructured alias in a selected helper keeps words identity",
    "const h = { words: statusLabel }; export function words(status: string) { const { words: w } = h; return w(status as never); }",
    "words(column.status)",
    true,
  ],
  [
    "fixed-name object field in a selected helper selects a plain sibling",
    'const h = { words: statusLabel, plain: (_status: string) => "plain" }; export function words(status: string) { return h.plain(status); }',
    "words(column.status)",
    false,
  ],
  [
    "fixed-name destructuring respects a shadowing parameter",
    'const h = { words: statusLabel }; export function words(h) { const { words: w } = h; return w("todo"); }',
    "words(column.status)",
    false,
  ],
  [
    "fixed-name alias cycle with no words terminates",
    "const first = second; const second = first; export const h = { words: first };",
    "h.words(column.status)",
    false,
  ],
  [
    "duplicate fixed key selects the last object method with words",
    'export const h = { words() { return "plain"; }, words(status: string) { return statusLabel(status as never); } };',
    "h.words(column.status)",
    true,
  ],
  [
    "duplicate fixed key selects the last plain object method",
    'export const h = { words(status: string) { return statusLabel(status as never); }, words() { return "plain"; } };',
    "h.words(column.status)",
    false,
  ],
  [
    "duplicate fixed key keeps the last words-function initializer identity",
    'export const h = { words: () => "plain", words: statusLabel };',
    "h.words(column.status)",
    true,
  ],
  [
    "duplicate fixed key with a later getter does not select the earlier method",
    'export const h = { words(status: string) { return statusLabel(status as never); }, get words() { return () => "plain"; } };',
    "h.words(column.status)",
    false,
  ],
  [
    "duplicate fixed key with a later setter does not select the earlier method",
    "export const h = { words(status: string) { return statusLabel(status as never); }, set words(value) {} };",
    "h.words(column.status)",
    false,
  ],
  [
    "duplicate fixed key with a later method replaces an earlier accessor",
    'export const h = { get words() { return () => "plain"; }, words(status: string) { return statusLabel(status as never); } };',
    "h.words(column.status)",
    true,
  ],
  [
    "fixed-name object member after an unread computed key is fixed",
    'declare const key: string; export const h = { [key]: () => "plain", ["words"](status: string) { return statusLabel(status as never); } };',
    "h.words(column.status)",
    true,
  ],
  [
    "fixed-name object member after an unread spread is fixed",
    "declare const extra: object; export const h = { ...extra, words: statusLabel };",
    "h.words(column.status)",
    true,
  ],
  [
    "duplicate fixed key selects the last static method with words",
    'export class H { static words() { return "plain"; } static words(status: string) { return statusLabel(status as never); } }',
    "H.words(column.status)",
    true,
  ],
  [
    "duplicate fixed key selects the last plain static method",
    'export class H { static words(status: string) { return statusLabel(status as never); } static words() { return "plain"; } }',
    "H.words(column.status)",
    false,
  ],
  [
    "duplicate fixed key words static field before a plain method still wins",
    'export class H { static words = statusLabel; static words() { return "plain"; } }',
    "H.words(column.status)",
    true,
  ],
  [
    "duplicate fixed key plain static field after a words method wins",
    'export class H { static words(status: string) { return statusLabel(status as never); } static words = () => "plain"; }',
    "H.words(column.status)",
    false,
  ],
  [
    "duplicate fixed key later static accessor hides an earlier method",
    'export class H { static words(status: string) { return statusLabel(status as never); } static get words() { return () => "plain"; } }',
    "H.words(column.status)",
    false,
  ],
  [
    "fixed-name static field wins over a later unread computed method",
    'declare const key: string; export class H { static words = statusLabel; static [key]() { return "plain"; } }',
    "H.words(column.status)",
    true,
  ],
  [
    "fixed-name static field after an unread computed field is fixed",
    'declare const key: string; export class H { static [key] = () => "plain"; static words = statusLabel; }',
    "H.words(column.status)",
    true,
  ],
  [
    "fixed-name static field after an unread static block is fixed",
    'export class H { static { this.words = () => "plain"; } static words = statusLabel; }',
    "H.words(column.status)",
    true,
  ],
  [
    "fixed-name static field can name another method of the same class",
    "export class H { static words = H.make; static make(status: string) { return statusLabel(status as never); } }",
    "H.words(column.status)",
    true,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      built.files["features/project/words.ts"] =
        `import { statusLabel } from "./board-model";\n${helper}\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      const taken = call.slice(0, call.search(/[.([]/));
      built.files[board] =
        imports(built.table, board, others) +
        `import { StatusPill } from "../../components/list/status";\nimport { ${taken} } from "./words";\n` +
        `export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{${call}}</span></header>;\n`;
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

for (const [body, refused] of [
  ["return statusLabel(status as never);", true],
  ['return "plain";', false],
] as const)
  test(
    `fixed-name helper in another canonical part ${refused ? "fails" : "passes"}`,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      built.table.inventory = [{ file: board, parts: ["status"] }];
      const priority = built.table.parts.find((part) => part.part === "priority");
      if (!priority) throw new Error("fixture needs priority");
      const file = priority.files[0];
      built.files[file] +=
        `\nimport { statusLabel } from "${posix.relative(posix.dirname(file), "features/project/board-model")}";\n` +
        `export function fixedCaption(status: string) { ${body} }\n`;
      const others = viewOf(built.table, "board").expected.filter((part) => part !== "status");
      built.files[board] =
        imports(built.table, board, others) +
        'import { StatusPill } from "../../components/list/status";\n' +
        `import { fixedCaption } from "${posix.relative(posix.dirname(board), file).replace(/\.tsx?$/, "")}";\n` +
        "export const ColumnHead = ({ column }) => <header><StatusPill>{column.status}</StatusPill><span>{fixedCaption(column.status)}</span></header>;\n";
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
    },
    rowLimit("short")
  );

// A view takes a part through `require(...)` only where `require` is the runtime's; a function of
// the file named `require` loads nothing, so the view still misses the part. A specifier inside
// parentheses or a type assertion is the same written path, and one the source computes names no
// module.
const issueCard = '"../../components/list/IssueCard"';
const shadow = "function require(_path: string) { return {}; } ";
for (const [name, take, refused] of [
  ["a view that takes its part through the real require passes", `require(${issueCard});`, false],
  [
    "a view whose only take of a part is a shadowed require misses it",
    `${shadow}require(${issueCard});`,
    true,
  ],
  [
    "a view that takes its part through a wrapped real require passes",
    `const { IssueCard: TakenCard } = require((${issueCard}) as string);\nvoid TakenCard;`,
    false,
  ],
  [
    "a view whose only take of a part is a wrapped shadowed require misses it",
    `${shadow}require((${issueCard}));`,
    true,
  ],
  [
    "a view whose only take of a part has a computed specifier misses it",
    'require(("../../components/list/" + "IssueCard"));',
    true,
  ],
  [
    "a view that takes its part through a wrapped runtime import passes",
    `void import((${issueCard})!);`,
    false,
  ],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const board = "features/project/IssueBoard.tsx";
      const taken =
        'import { IssueCard } from "../../components/list/IssueCard";\nvoid IssueCard;\n';
      expect(built.files[board]).toContain(taken);
      built.files[board] = built.files[board].replace(taken, `${take}\n`);
      const result = await census(treeOf(built));
      if (refused) {
        expect(result.code, result.output).toBe(1);
        expect(result.hits, result.output).toEqual([
          expect.stringMatching(
            /^hit features\/project\/IssueBoard\.tsx, [^:]+: view-misses-part issue-card: view board$/
          ),
        ]);
      } else {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
      }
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
    `stale-exception: ${exception.file}${
      productionTable.exceptions.find((item) => item.file === exception.file) === exception
        ? ""
        : ` (${exception.elements[0].kind})`
    }`,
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
      if (exception.elements[0].kind === "VariableDeclaration")
        built.files[exception.file] = built.files[exception.file].replace("const ;", "");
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

// The rules read private names only from the urgency part, and the labels map and chip shape
// only from the labels part: on another part such a field would turn its rule off with no hit,
// so a table that moves one there is malformed.
for (const [name, field] of [
  ["privateNames, labels-map and chip-shape each on its own part, none on another part, pass", ""],
  ["privateNames moved from urgency to another part is a malformed table", "privateNames"],
  ["a labels-map drawing moved from labels to another part is a malformed table", "labels-map"],
  ["a chip-shape drawing moved from labels to another part is a malformed table", "chip-shape"],
] as const)
  test(
    name,
    async () => {
      const built = fixture();
      const part = (id: string): Part => {
        const found = built.table.parts.find((item) => item.part === id);
        if (!found) throw new Error(`fixture needs ${id}`);
        return found;
      };
      const holder = part("holder");
      if (field === "privateNames") {
        delete part("urgency").privateNames;
        holder.privateNames = [holder.names[0]];
      } else if (field !== "") {
        const labels = part("labels");
        labels.drawing = labels.drawing?.filter((kind) => kind !== field);
        holder.drawing = [...(holder.drawing ?? []), field];
      }
      const result = await census(treeOf(built));
      if (field === "") {
        expect(result.hits).toEqual([]);
        expect(result.code, result.output).toBe(0);
      } else {
        expect(result.code).toBe(1);
        expect(result.output).toContain("UNKNOWN:");
        expect(result.output).toContain(
          `malformed table: ${field === "privateNames" ? field : `drawing ${field}`} of holder`
        );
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
    `status words handed to a call fail at the call and not at a copied snapshot, with the ${snapshotFirst ? "snapshot" : "drawing"} drawn first`,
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
      const recordLine = lines.indexOf("record(box, statusLabel(status));") + 1;
      expect(result.code, result.output).toBe(1);
      expect(
        result.hits.some((hit) =>
          hit.startsWith(
            `hit ${file}:${recordLine}: outside-the-set status: status words through an unread call of record`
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

test(
  "repeated holders' unread calls each fail on their own line",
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
        /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words through an unread call of second$/
      ),
      expect.stringMatching(
        /^hit features\/consumer\/Consumer\.tsx:\d+: outside-the-set status: status words through an unread call of first$/
      ),
    ]);
  },
  rowLimit("short")
);

test(
  "the announcement exception permits only its exact call, not a private span using the same helper",
  async () => {
    const built = fixture(true);
    const file = "features/project/IssueBoard.tsx";
    built.files[file] +=
      "\nexport const PrivateMove = ({key, target, position, column}) => <span>{announceMove(key, target.status, position + 1, column.length)}</span>;\n";
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(result.hits, result.output).toEqual([
      expect.stringMatching(
        /^hit features\/project\/IssueBoard\.tsx:\d+: outside-the-set status: status words drawn in <span>$/
      ),
    ]);
    expect(result.output).toContain(`count exceptions used: ${built.table.exceptions.length}`);
  },
  rowLimit("short")
);

test(
  "the parent-status dialog exception does not permit the same component under another local import name",
  async () => {
    const built = fixture(true);
    const file = "features/project/IssueBoard.tsx";
    built.files[file] +=
      '\nimport { ParentStatusDialog as MoveConfirmation } from "../issue/parent-status/ParentStatusDialog";\nexport const OtherQuestion = ({question}) => <MoveConfirmation question={question} />;\n';
    const line =
      built.files[file].split("\n").findIndex((line) => line.includes("<MoveConfirmation ")) + 1;
    expect(line).toBeGreaterThan(0);
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(result.hits, result.output).toEqual([
      expect.stringMatching(
        new RegExp(`^hit features/project/IssueBoard\\.tsx:${line}: outside-the-set status:`)
      ),
    ]);
  },
  rowLimit("short")
);

test(
  "the board-move binder exception does not permit a private span using the same hook result",
  async () => {
    const built = fixture(true);
    const file = "features/project/IssueBoard.tsx";
    built.files[file] +=
      "\nexport const PrivateBoardMove = ({project, labels, isVisible}) => <span>{useBoardMoves(project, labels, isVisible).error}</span>;\n";
    const line =
      built.files[file]
        .split("\n")
        .findIndex((line) => line.includes("export const PrivateBoardMove")) + 1;
    expect(line).toBeGreaterThan(0);
    const result = await census(treeOf(built));
    expect(result.code, result.output).toBe(1);
    expect(result.hits, result.output).toEqual([
      expect.stringMatching(
        new RegExp(`^hit features/project/IssueBoard\\.tsx:${line}: outside-the-set status:`)
      ),
    ]);
    expect(result.output).toContain(`count exceptions used: ${built.table.exceptions.length}`);
  },
  rowLimit("short")
);

// The issue map's card and the issue page's own facts in Details draw the status mark through
// the shared set. Each row reads the head's file and its line of the production table: the head's
// file has no hit, and the private drawing the file had before (the card's status words in a span
// of its own, the issue's status word handed to the facts as a plain string) put back in it is
// the file's one hit, at the line it stands on.
const headMemberCases: {
  name: string;
  file: string;
  /** The private drawing the row puts back: the head's text it replaces, the drawing, the import
   *  of the status words the drawing calls, and the words of its one hit after the rule, at the
   *  drawing's line. */
  restore?: { head: string; drawing: string; words: string; hit: (line: number) => string };
}[] = [
  {
    name: "the head's issue map card, drawn through the shared status and priority marks, passes",
    file: "features/issue-map/IssueMap.tsx",
  },
  {
    name: "the head's issue map card with its status words back in a span of its own fails",
    file: "features/issue-map/IssueMap.tsx",
    restore: {
      head: '<StatusWord status={card.status} wording="plain" />',
      drawing: "<span>{statusText(card.status)}</span>",
      words: 'import { statusText } from "../project/board-model";',
      hit: () => "status words drawn in <span>",
    },
  },
  {
    name: "the head's issue page facts, whose Status fact draws the shared status mark, pass",
    file: "features/issue-page/details-more.tsx",
  },
  {
    name: "the head's issue page facts with the issue's status word back as a plain string fail",
    file: "features/issue-page/details-more.tsx",
    restore: {
      head: '{ id: issue.key, text: issue.title, type: "issue" }',
      drawing:
        '{ id: issue.key, state: issueStatusWord(issue.status), text: issue.title, type: "issue" }',
      words: 'import { issueStatusWord } from "./page-words";',
      hit: (line) =>
        `status words in a literal in the initializer of node at features/issue-page/details-more.tsx:${line}`,
    },
  },
];
for (const row of headMemberCases)
  test(
    row.name,
    async () => {
      const built = fixture();
      built.table.inventory = productionTable.inventory.filter(
        (member) => member.file === row.file
      );
      expect(built.table.inventory, `parts.json lists ${row.file}`).toHaveLength(1);
      const head = readFileSync(new URL(`../../web/src/${row.file}`, import.meta.url), "utf8");
      const { restore } = row;
      if (restore === undefined) {
        built.files[row.file] = head;
        const result = await census(treeOf(built));
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
        expect(result.output).toContain(`member ${row.file} takes `);
        return;
      }
      expect(head.split(restore.head), `${row.file} holds its drawing once`).toHaveLength(2);
      built.files[row.file] = `${restore.words}\n${head.replace(restore.head, restore.drawing)}`;
      const line =
        built.files[row.file].split("\n").findIndex((text) => text.includes(restore.drawing)) + 1;
      const result = await census(treeOf(built));
      expect(result.code, result.output).toBe(1);
      expect(result.hits, result.output).toEqual([
        `hit ${row.file}:${line}: outside-the-set status: ${restore.hit(line)}`,
      ]);
    },
    rowLimit("short")
  );

// In every status member, not only a declared view's, the census follows a words function that a
// field of another module's exported `const` object holds: the field names the function by a
// fixed name, as an exported `const` alias does. Each row reads the head's file, which no
// declared view lists, its line of the production table and the module the field lives in. The
// field's function drawn in a private element or handed to a component's prop is the file's one
// hit, at the drawing's line; the same reference drawn as the mark's own is none.
const fieldWordsCases: {
  name: string;
  file: string;
  /** The head's text the row replaces, and the drawing it writes there. */
  head: string;
  drawing: string;
  /** Lines the row puts above the head's file. */
  binding?: string;
  /** Modules beside the head's file: each path, with its text, or the head's own file where the
   *  text is undefined. */
  modules: Record<string, string | undefined>;
  /** The words of the one hit at the drawing's line; undefined where the row expects none. */
  hit?: string;
}[] = [
  // `PAGE_WORDS` (`NoTooltips.tsx`) holds `issueStatusWord` in a shorthand field, and the issue
  // page facts already import it.
  ...(
    [
      [
        "the issue page facts handing PAGE_WORDS' status word to the Status fact as a plain value fail",
        "PAGE_WORDS.issueStatusWord(issue.status)",
        "status words through an unread render of <FocusedNodeFacts>",
      ],
      [
        "the issue page facts drawing PAGE_WORDS' status word in a span of their own fail",
        "<span>{PAGE_WORDS.issueStatusWord(issue.status)}</span>",
        "status words drawn in <span>",
      ],
      [
        "the issue page facts drawing the Status fact through the shared status mark with PAGE_WORDS pass",
        '<StatusWord status={issue.status} wording="page" words={PAGE_WORDS} />',
        undefined,
      ],
    ] as const
  ).map(([name, drawing, hit]) => ({
    name,
    file: "features/issue-page/details-more.tsx",
    head: '<StatusWord status={issue.status} wording="page" words={PAGE_WORDS} />',
    drawing,
    modules: { "features/issue-page/NoTooltips.tsx": undefined },
    hit,
  })),
  // A module of the row's own holds `statusText` in a field of an exported `const` object.
  ...(
    [
      [
        "a status member outside the views drawing a words function an exported const object's field holds fails",
        "export const probeH = { w: statusText };",
        "",
        "<span>{probeH.w(issue.status)}</span>",
        "status words drawn in <span>",
      ],
      [
        "a status member outside the views drawing a words function an exported const object's shorthand field holds fails",
        "export const probeH = { statusText };",
        "",
        "<span>{probeH.statusText(issue.status)}</span>",
        "status words drawn in <span>",
      ],
      [
        "a status member outside the views drawing a words function it destructures from an exported const object fails",
        "export const probeH = { w: statusText };",
        "\nconst { w: probeW } = probeH;",
        "<span>{probeW(issue.status)}</span>",
        "status words drawn in <span>",
      ],
      [
        "a status member outside the views drawing an exported const object's words field in the status mark passes",
        "export const probeH = { w: statusText };",
        "",
        "<StatusPill>{probeH.w(issue.status)}</StatusPill>",
        undefined,
      ],
    ] as const
  ).map(([name, module, destructure, drawing, hit]) => ({
    name,
    file: "features/refs/RefPreview.tsx",
    head: "<StatusPill>{statusText(issue.status)}</StatusPill>",
    drawing,
    binding: `import { probeH } from "./probe-words";${destructure}`,
    modules: {
      "features/refs/probe-words.ts": `import { statusText } from "../project/board-model";\n${module}\n`,
    },
    hit,
  })),
];
for (const row of fieldWordsCases)
  test(
    row.name,
    async () => {
      const built = fixture();
      built.table.inventory = productionTable.inventory.filter(
        (member) => member.file === row.file
      );
      expect(built.table.inventory, `parts.json lists ${row.file}`).toHaveLength(1);
      const head = readFileSync(new URL(`../../web/src/${row.file}`, import.meta.url), "utf8");
      expect(head.split(row.head), `${row.file} holds ${row.head} once`).toHaveLength(2);
      built.files[row.file] =
        `${row.binding === undefined ? "" : `${row.binding}\n`}${head.replace(row.head, row.drawing)}`;
      for (const [module, text] of Object.entries(row.modules))
        built.files[module] =
          text ?? readFileSync(new URL(`../../web/src/${module}`, import.meta.url), "utf8");
      const result = await census(treeOf(built));
      if (row.hit === undefined) {
        expect(result.hits, result.output).toEqual([]);
        expect(result.code, result.output).toBe(0);
        return;
      }
      const line =
        built.files[row.file].split("\n").findIndex((text) => text.includes(row.drawing)) + 1;
      expect(result.code, result.output).toBe(1);
      expect(result.hits, result.output).toEqual([
        `hit ${row.file}:${line}: outside-the-set status: ${row.hit}`,
      ]);
    },
    rowLimit("short")
  );
