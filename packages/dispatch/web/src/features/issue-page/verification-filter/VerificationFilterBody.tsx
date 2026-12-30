import {
  type KeyboardEvent,
  type MouseEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import type { Actor, CheckBlock } from "../../../api/types";
import { Chip } from "../../../components/Chip";
import { shortCommit } from "../../../lib/commits";
import {
  pageFailedText,
  pageGuideBg,
  pageHairBg,
  pageKindBullet,
  pageKindTag,
  pagePaneBg,
  pagePaperBg,
  pageStateText,
  pageWordsText,
} from "../../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { useAgentText } from "../../refs/AgentName";
import { EditedMark } from "../../refs/PostMarks";
import { postDeletion } from "../../refs/post-marks";
import {
  PublishedReferenceNames,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference } from "../../refs/routes";
import { useKeymap } from "../../shell/keymap";
import { agentRoleWord } from "../agent-role";
import { CutWords } from "../CutWords";
import { chipName } from "../first-line";
import type { NodeChip, TreeNode } from "../issue-tree";
import { NodeFacts } from "../NodeFacts";
import { NodeGlyph } from "../NodeGlyph";
import { NODE_EDITED_MARKS } from "../NodeRow";
import { DeletedLine, NodeParentLine } from "../node-line";
import { shortDay } from "../node-time";
import type { OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import {
  authorKind,
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  GAP_LINES,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  NODE_TYPE_NAMES,
  STATE_LINES,
  type StatementState,
  sentenceCase,
  VERIFICATION_WORDS,
} from "../page-words";
import { RowText } from "../RowText";
import { FailedReadLine } from "../slots/failed-read-line";
import { useAddressActed, useAddressLanding } from "../spec-filter/address-landing";
import { moveToRow } from "../useTreeKeymap";
import {
  type CheckReading,
  STATEMENT_STATES,
  type StatementReading,
  statementCounts,
  type VerificationReading,
  verificationReading,
} from "./statement-state";

const VERIFICATION_READS = ["coverage", "results", "blocks"] as const;

export type VerificationRead = (typeof VERIFICATION_READS)[number];

export type VerificationReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | {
      readonly state: "failed";
      readonly failed: Partial<Record<VerificationRead, FailedRead>>;
    };

export interface FailedRead {
  readonly failure: number;
  readonly retry: () => void;
  readonly retrying: boolean;
}

export function queryTyped(query: string): boolean {
  return query.trim() !== "";
}

export function VerificationFilterBody({
  addressActs,
  addressed,
  checks,
  context,
  namesLine,
  published,
  reads,
  readsSettled = false,
  reveal,
  view,
  whole,
}: {
  addressActs?: RefObject<AbortController | undefined>;
  addressed?: { readonly named: ReadonlySet<string>; readonly tell: (drawn: boolean) => void };
  checks: readonly CheckBlock[];
  context: ReadonlySet<string>;
  namesLine: OutlineReads["names"];
  published: PublishedReferences;
  reads: VerificationReads;
  readsSettled?: boolean;
  reveal?: string;
  view: TreeNode;
  whole: TreeNode | undefined;
}): ReactNode {
  const queried = whole !== undefined;
  const read = useMemo(() => verificationReading({ checks, view }), [checks, view]);
  const issue = useMemo(
    () => (whole === undefined ? read : verificationReading({ checks, view: whole })),
    [checks, read, whole]
  );
  const statements = useMemo(() => drawnStatements(read, issue, queried), [issue, queried, read]);
  const table = useMemo(() => drawnTable(read, issue, queried), [issue, queried, read]);
  const [only, setOnly] = useState<StatementState | undefined>(undefined);
  const counts = useMemo(() => statementCounts(issue.statements), [issue]);
  const shown = useMemo(
    () => (only === undefined ? statements : statements.filter(({ state }) => state === only)),
    [only, statements]
  );
  const loose = only === undefined ? table.loose : NO_ROWS;
  const others = only === undefined ? table.others : NO_ROWS;
  const holds = issue.statements.length > 0 || issue.loose.length > 0 || issue.others.length > 0;
  const matched = read.statements.length > 0 || read.loose.length > 0 || read.others.length > 0;
  const answered = reads.state === "answered";
  const rows = answered && holds ? treeRows(view.id, shown, loose, others) : [];
  const failed = reads.state === "failed" ? reads.failed : undefined;
  const failedLines = [
    ...VERIFICATION_READS.flatMap((read) => {
      const line = failed?.[read];
      return line === undefined
        ? []
        : [
            {
              failure: line.failure,
              key: read,
              message: UNREADABLE_LINES[read],
              retry: line.retry,
              retrying: line.retrying,
            },
          ];
    }),
    ...namesLine,
  ];
  useLayoutEffect(() => {
    if (!answered || addressed === undefined) return;
    const readings = [...shown, ...shown.flatMap((statement) => statement.checks), ...loose];
    const nodes = [...readings.map(({ node }) => node), ...others];
    addressed.tell(nodes.some(({ id }) => addressed.named.has(id)));
  }, [addressed, answered, loose, others, shown]);
  const { lines } = useKnownReferences();
  const statementNames = useMemo<ReadonlyMap<string, string>>(
    () =>
      new Map(
        issue.statements.flatMap(({ node: { reference } }): [string, string][] => {
          const line = reference === undefined ? undefined : lines.get(reference);
          return reference === undefined || line === undefined
            ? []
            : [[reference, chipName(parseNodeReference(reference), line)]];
        })
      ),
    [issue, lines]
  );
  const [rovingId, setRovingId] = useState(view.id);
  if (rovingId !== view.id && !rows.includes(rovingId)) setRovingId(view.id);
  const { acted, following } = useAddressActed(addressActs);
  const addressRow =
    readsSettled && reveal !== undefined && rows.includes(reveal) ? reveal : undefined;
  const [stopGiven, setStopGiven] = useState<string | undefined>(undefined);
  const [keyMovedIn, setKeyMovedIn] = useState<string | undefined>(undefined);
  if (addressRow !== undefined && stopGiven !== `${following}:${addressRow}`) {
    setStopGiven(`${following}:${addressRow}`);
    if (keyMovedIn !== following && !acted) setRovingId(addressRow);
  }
  const tabIndexFor = (id: string): 0 | -1 => (id === rovingId ? 0 : -1);
  const tree = useRef<HTMLDivElement>(null);
  useAddressLanding({ acts: addressActs, drawn: rows.join(" "), id: addressRow, tree });
  const [presses, setPresses] = useState<ReadonlyMap<string, boolean>>(() => new Map());
  if (presses.size > 0 && [...presses.keys()].some((id) => !rows.includes(id))) {
    setPresses(new Map([...presses].filter(([id]) => rows.includes(id))));
  }
  const press = (id: string, pressed: boolean | undefined) => {
    setPresses((held) => {
      if (held.get(id) === pressed) return held;
      const next = new Map(held);
      if (pressed === undefined) next.delete(id);
      else next.set(id, pressed);
      return next;
    });
  };
  const checksOf = (row: HTMLElement): { drawn: boolean; id: string }[] => {
    const reached = row.matches(CHECK_ROW)
      ? [row]
      : row.matches(STATEMENT_ROW)
        ? [...row.querySelectorAll<HTMLElement>(CHECK_ROW)]
        : [];
    return reached.flatMap((check) => {
      const id = check.dataset.verificationRow;
      return id === undefined
        ? []
        : [{ drawn: check.getAttribute("aria-expanded") === "true", id }];
    });
  };
  const pressChecks = (row: HTMLElement): boolean => {
    const reached = checksOf(row);
    const open = !reached.every((check) => check.drawn);
    for (const check of reached) press(check.id, open);
    return reached.length > 0;
  };
  const keepChecks = (row: HTMLElement): boolean => {
    const reached = checksOf(row);
    for (const check of reached) {
      press(check.id, presses.get(check.id) === true ? undefined : true);
    }
    return reached.length > 0;
  };
  const rowElements = () => [...(tree.current?.querySelectorAll<HTMLElement>(TREE_ROW) ?? [])];
  const rowInHand = (): HTMLElement | null => {
    const focus = document.activeElement;
    if (!(focus instanceof HTMLElement) || focus.isContentEditable) return null;
    if (focus.matches("input, select, textarea")) return null;
    const row = focus.closest<HTMLElement>(TREE_ROW);
    return row !== null && tree.current?.contains(row) === true ? row : null;
  };
  const moveTo = (to: HTMLElement | null | undefined) => {
    if (to == null) return;
    const id = to.dataset.verificationRow;
    if (id !== undefined) {
      setRovingId(id);
      setKeyMovedIn(following);
    }
    moveToRow(to);
  };
  const step = (by: 1 | -1) => {
    const row = rowInHand();
    const elements = rowElements();
    const at = row === null ? -1 : elements.indexOf(row);
    if (at !== -1) moveTo(elements[Math.min(Math.max(at + by, 0), elements.length - 1)]);
  };
  const checkBeside = () => {
    const row = rowInHand();
    return row?.matches(STATEMENT_ROW) === true ? row.querySelector<HTMLElement>(CHECK_ROW) : null;
  };
  const statementAbove = () => {
    const row = rowInHand();
    return row?.matches(CHECK_ROW) === true
      ? (row.parentElement?.closest<HTMLElement>(STATEMENT_ROW) ?? null)
      : null;
  };
  const rowWithChecks = () => {
    const row = rowInHand();
    return row !== null && checksOf(row).length > 0 ? row : null;
  };
  useKeymap("issue", [
    {
      action: "issue.tree-next",
      effect: "moves the reader",
      palette: false,
      run: () => step(1),
      when: () => rowInHand() !== null,
    },
    {
      action: "issue.tree-previous",
      effect: "moves the reader",
      palette: false,
      run: () => step(-1),
      when: () => rowInHand() !== null,
    },
    {
      action: "issue.tree-first",
      effect: "moves the reader",
      palette: false,
      run: () => moveTo(rowElements()[0]),
      when: () => rowInHand() !== null,
    },
    {
      action: "issue.tree-last",
      effect: "moves the reader",
      palette: false,
      run: () => moveTo(rowElements().at(-1)),
      when: () => rowInHand() !== null,
    },
    {
      action: "issue.tree-unfold",
      effect: "moves the reader",
      label: "Move to the focused statement's first check",
      palette: false,
      run: () => moveTo(checkBeside()),
      when: () => checkBeside() !== null,
    },
    {
      action: "issue.tree-fold",
      effect: "moves the reader",
      label: "Move to the focused check's statement",
      palette: false,
      run: () => moveTo(statementAbove()),
      when: () => statementAbove() !== null,
    },
    {
      action: "issue.verification-facts",
      effect: "moves nothing",
      run: () => {
        const row = rowWithChecks();
        if (row !== null) pressChecks(row);
      },
      when: () => {
        const row = rowWithChecks();
        return row !== null && row === document.activeElement;
      },
    },
    {
      action: "issue.tree-pin",
      effect: "moves nothing",
      label: "Keep the facts of the focused row's checks open",
      palette: false,
      run: () => {
        const row = rowWithChecks();
        if (row !== null) keepChecks(row);
      },
      when: () => rowWithChecks() !== null,
    },
  ]);
  const drawnBody = (
    <div className={BODY} data-verification-body="">
      {}
      {failedLines.map((line) => (
        <div data-verification-unreadable={line.key} key={line.key}>
          <FailedReadLine
            failure={line.failure}
            message={line.message}
            onRetry={line.retry}
            retrying={line.retrying}
          />
        </div>
      ))}
      {}
      <div
        aria-label={CONTROL_LABELS.tree}
        className="flex min-w-0 flex-col"
        ref={tree}
        role="tree"
        tabIndex={-1}
      >
        {!answered ? null : !holds ? (
          <p className={`text-sm leading-5 ${pageQuietText}`} role="none" {...pageChrome}>
            {EMPTY_STATE_LINES.verification}
          </p>
        ) : (
          <>
            <div
              aria-level={1}
              className="flex min-w-0 flex-col"
              data-node-id={view.id}
              data-node-row=""
              data-verification-issue=""
              data-verification-row={view.id}
              role="treeitem"
              tabIndex={tabIndexFor(view.id)}
            >
              <Summary counts={counts} reading={issue} />
              <Chips
                counts={counts}
                onlyState={only}
                onPress={setOnly}
                total={issue.statements.length}
              />
            </div>
            <div className={TABLE} data-verification-table="">
              <Headings />
              {shown.map((statement) => (
                <Statement
                  context={context.has(statement.node.id)}
                  key={statement.node.id}
                  onPress={press}
                  onPressChecks={pressChecks}
                  presses={presses}
                  statement={statement}
                  statementNames={statementNames}
                  tabIndexFor={tabIndexFor}
                />
              ))}
              {}
              {!matched || (only !== undefined && shown.length === 0) ? (
                <p
                  className={`${CELL} text-sm leading-5 ${pageQuietText}`}
                  data-verification-none=""
                  role="none"
                  {...pageChrome}
                >
                  {matched ? EMPTY_STATE_LINES.verification_none : EMPTY_STATE_LINES.no_match}
                </p>
              ) : null}
              {loose.map((check) => (
                <Check
                  check={check}
                  kept={table.kept.get(check.node.id) ?? NO_KEPT_RESULTS}
                  key={check.node.id}
                  loose={true}
                  onPress={press}
                  pressed={presses.get(check.node.id)}
                  row={check.node.id}
                  statementNames={statementNames}
                  tabIndex={tabIndexFor(check.node.id)}
                />
              ))}
              {others.map((node) => (
                <OtherRow key={node.id} node={node} tabIndex={tabIndexFor(node.id)} />
              ))}
            </div>
          </>
        )}
      </div>
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

interface DrawnChecks {
  readonly checks: readonly CheckReading[];
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  readonly lifted: ReadonlySet<string>;
}

interface DrawnStatement extends StatementReading {
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  readonly elsewhere: number;
}

function drawnStatements(
  read: VerificationReading,
  issue: VerificationReading,
  queried: boolean
): DrawnStatement[] {
  const standing = new Map(issue.statements.map((statement) => [statement.node.id, statement]));
  return read.statements.map((statement) => {
    const held = standing.get(statement.node.id) ?? statement;
    const drawn = new Set(held.checks.map((check) => check.node.id)).size;
    const { checks, kept } = queried
      ? keptChecks(statement.checks, statement.node.children, held.checks)
      : { checks: statement.checks, kept: NO_KEPT_CHECKS };
    return {
      ...statement,
      checks,
      elsewhere: (held.node.counts?.checks ?? 0) - drawn,
      kept,
      state: held.state,
    };
  });
}

interface DrawnTable {
  readonly loose: readonly CheckReading[];
  readonly kept: ReadonlyMap<string, ReadonlySet<string>>;
  readonly others: readonly TreeNode[];
}

function drawnTable(
  read: VerificationReading,
  issue: VerificationReading,
  queried: boolean
): DrawnTable {
  if (!queried) return { kept: NO_KEPT_CHECKS, loose: read.loose, others: read.others };
  const { checks, kept, lifted } = keptChecks(read.loose, read.others, issue.loose);
  return { kept, loose: checks, others: read.others.filter((node) => !lifted.has(node.id)) };
}

const NO_KEPT_CHECKS: ReadonlyMap<string, ReadonlySet<string>> = new Map();
const NO_KEPT_RESULTS: ReadonlySet<string> = new Set();

const NO_ROWS: readonly never[] = [];

function keptChecks(
  own: readonly CheckReading[],
  rows: readonly TreeNode[],
  held: readonly CheckReading[]
): DrawnChecks {
  const kept = new Map<string, Set<string>>();
  const keep = (check: string, result: string) => {
    const results = kept.get(check);
    if (results === undefined) kept.set(check, new Set([result]));
    else results.add(result);
  };
  for (const check of own) {
    const latest = (held.find((one) => one.node.id === check.node.id) ?? check).latest;
    for (const result of [check.latest, ...check.earlier]) {
      if (result !== undefined && result.id !== latest?.id) keep(check.node.id, result.id);
    }
  }
  const ownIds = new Set(own.map((check) => check.node.id));
  const drawn = new Set(ownIds);
  const lifted = new Set<string>();
  for (const row of rows) {
    const parent = row.type === "result" ? row.parentLine?.id : undefined;
    if (parent === undefined || ownIds.has(parent)) continue;
    const check = held.find((one) => one.node.id === parent);
    if (check === undefined) continue;
    drawn.add(parent);
    lifted.add(row.id);
    if (check.latest?.id !== row.id) keep(parent, row.id);
  }
  const heldIds = new Set(held.map((check) => check.node.id));
  return {
    checks: [
      ...held.filter((check) => drawn.has(check.node.id)),
      ...own.filter((check) => !heldIds.has(check.node.id)),
    ],
    kept,
    lifted,
  };
}

function treeRows(
  issue: string,
  statements: readonly StatementReading[],
  loose: readonly CheckReading[],
  others: readonly TreeNode[]
): string[] {
  return [
    issue,
    ...statements.flatMap((statement) => [
      statement.node.id,
      ...statement.checks.map((check) => checkRowId(statement.node.id, check.node.id)),
    ]),
    ...loose.map((check) => check.node.id),
    ...others.map((node) => node.id),
  ];
}

function checkRowId(statement: string, check: string): string {
  return `${statement} ${check}`;
}

const UNREADABLE_LINES: Readonly<Record<VerificationRead, string>> = {
  blocks: STATE_LINES.verification_unreadable,
  coverage: STATE_LINES.coverage_unreadable,
  results: STATE_LINES.results_unreadable,
};

const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];
export const CAP = `text-xs leading-4 font-semibold tracking-[0.08em] uppercase ${pageQuietText}`;

const BODY =
  "mx-auto mt-2.5 mb-[120px] flex w-full min-w-0 max-w-[calc(100%-20px)] flex-col min-[761px]:mt-[22px] min-[761px]:w-[1180px] min-[761px]:max-w-[calc(100%-48px)]";

const TABLE = `flex min-w-0 flex-col gap-2 ${pageLineBorder} min-[761px]:gap-0 min-[761px]:overflow-hidden min-[761px]:rounded-[10px] min-[761px]:border min-[761px]:bg-page-paper`;

const ROW = `rounded-[8px] border ${pageLineBorder} ${pagePaperBg} min-[761px]:rounded-none min-[761px]:border-x-0 min-[761px]:border-t-0 min-[761px]:last:border-b-0`;

const STATEMENT_COLUMNS =
  "min-w-0 grid-cols-[minmax(0,1fr)] min-[761px]:grid-cols-[minmax(0,38%)_minmax(0,62%)]";

const CHECK_COLUMNS =
  "grid min-w-0 grid-cols-[minmax(0,1fr)] min-[761px]:grid-cols-[minmax(0,58%)_minmax(0,42%)]";

const CELL = "min-w-0 px-3 py-[11px]";

const RESULT_FACTS = "mt-1 min-w-0 [&_dl]:grid-cols-[fit-content(50%)_minmax(0,1fr)]";

const OWN_PRESS = "a, button, [data-node-body]";

function pressIsOwn(event: MouseEvent<HTMLElement>): boolean {
  const owner = event.target instanceof Element ? event.target.closest(OWN_PRESS) : null;
  return owner !== null && event.currentTarget.contains(owner);
}

const TREE_ROW = "[data-node-row]";
const CHECK_ROW = "[data-verification-check]";
const STATEMENT_ROW = "[data-verification-card]";

const STATEMENT_TONES: Readonly<Record<StatementState, string>> = {
  met: pageStateText.passed,
  not_met: pageStateText.failed,
  unknown: pageStateText.quiet,
};

const STATEMENT_FILLS: Readonly<Record<StatementState, string>> = {
  met: "bg-page-passed",
  not_met: "bg-page-failed",
  unknown: pageHairBg,
};

function checkTone(state: CheckState): string {
  if (state === "passed") return pageStateText.passed;
  return state === "failed" ? pageStateText.failed : pageStateText.quiet;
}

function Summary({
  counts,
  reading,
}: {
  counts: Readonly<Record<StatementState, number>>;
  reading: VerificationReading;
}): ReactNode {
  const { commit, covered } = reading;
  const total = reading.statements.length;
  const inState = useMemo(() => {
    const byState = new Map<string, CheckState | undefined>();
    for (const check of [
      ...reading.statements.flatMap((statement) => statement.checks),
      ...reading.loose,
    ]) {
      byState.set(check.node.id, check.state);
    }
    const counted = new Map<CheckState | undefined, number>();
    for (const held of byState.values()) counted.set(held, (counted.get(held) ?? 0) + 1);
    return counted;
  }, [reading]);
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-[18px] rounded-[10px] border px-[18px] py-3.5 ${pageLineBorder} ${pagePaperBg}`}
      data-verification-summary=""
    >
      <p className={`text-sm leading-5 font-semibold ${pageInkText}`} data-verification-covered="">
        <span {...authorText}>{covered}</span> <span {...pageChrome}>{VERIFICATION_WORDS.of}</span>{" "}
        <span {...authorText}>{total}</span>{" "}
        <span {...pageChrome}>{VERIFICATION_WORDS.covered}</span>
      </p>
      <span
        aria-hidden="true"
        className={`flex h-3 min-w-[220px] flex-1 overflow-hidden rounded-[6px] ${pageGuideBg}`}
        data-verification-bar=""
      >
        {STATEMENT_STATES.filter((state) => counts[state] > 0).map((state) => (
          <i
            className={`block h-full ${STATEMENT_FILLS[state]}`}
            key={state}
            style={{ width: `${(counts[state] / Math.max(total, 1)) * 100}%` }}
          />
        ))}
      </span>
      <p
        className={`flex min-w-0 flex-wrap gap-[14px] text-sm leading-5 ${pageMutedText}`}
        data-verification-legend=""
      >
        {STATEMENT_STATES.map((state) => (
          <span className="inline-flex items-center gap-[5px]" key={state}>
            <NodeGlyph
              className={`size-3 shrink-0 ${STATEMENT_TONES[state]}`}
              token={GLYPH_TOKENS.statements[state]}
            />
            <span className={pageInkText} {...authorText}>
              {counts[state]}
            </span>
            <span {...pageChrome}>{VERIFICATION_WORDS.states[state]}</span>
          </span>
        ))}
      </p>
      <p
        className={`flex min-w-0 basis-full flex-wrap gap-x-[14px] gap-y-1 text-xs leading-5 ${pageMutedText}`}
        data-verification-check-legend=""
      >
        {CHECK_STATES.map((state) => (
          <span
            className="inline-flex items-center gap-[5px]"
            data-check-legend-state={state}
            key={state}
          >
            <NodeGlyph
              className={`size-3 shrink-0 ${checkTone(state)}`}
              token={GLYPH_TOKENS.states.check[state]}
            />
            <span className={pageInkText} {...authorText}>
              {inState.get(state) ?? 0}
            </span>
            <span {...pageChrome}>{NODE_STATE_WORDS.check[state]}</span>
          </span>
        ))}
      </p>
      {commit === undefined ? null : (
        <p className={`min-w-0 text-sm leading-5 ${pageMutedText}`} data-verification-commit="">
          <span {...pageChrome}>{VERIFICATION_WORDS.commit}</span>{" "}
          <code className={`font-mono break-all ${pageInkText}`} {...authorText}>
            {shortCommit(commit)}
          </code>
        </p>
      )}
    </div>
  );
}

const VERIFICATION_CHIP_ORDER = [undefined, ...STATEMENT_STATES] as const;

function Chips({
  counts,
  onlyState,
  onPress,
  total,
}: {
  counts: Readonly<Record<StatementState, number>>;
  onlyState: StatementState | undefined;
  onPress: (state: StatementState | undefined) => void;
  total: number;
}): ReactNode {
  return (
    <div className="my-[14px] flex min-w-0 flex-wrap gap-1.5" data-verification-chips="">
      {VERIFICATION_CHIP_ORDER.map((state) => {
        const selected = state === onlyState;
        const name = state ?? "all";
        return (
          <Chip
            hooks={{ "data-verification-chip": name }}
            key={name}
            onClick={() => onPress(selected ? undefined : state)}
            pageShape="pill"
            selected={selected}
          >
            <span {...pageChrome}>
              {state === undefined ? VERIFICATION_WORDS.all : VERIFICATION_WORDS.states[state]}
            </span>{" "}
            <span className="text-xs font-medium" {...authorText}>
              {state === undefined ? total : counts[state]}
            </span>
          </Chip>
        );
      })}
    </div>
  );
}

function Headings(): ReactNode {
  return (
    <div
      className={`hidden border-b ${STATEMENT_COLUMNS} ${pageLineBorder} ${pagePaneBg} min-[761px]:grid`}
      data-verification-head=""
      role="none"
    >
      <span className={`${CELL} ${CAP}`} {...pageChrome}>
        {sentenceCase(NODE_TYPE_NAMES.requirement)}
      </span>
      <span className={CHECK_COLUMNS}>
        <span className={`${CELL} ${CAP}`} {...pageChrome}>
          {VERIFICATION_WORDS.checks}
        </span>
        <span className={`${CELL} ${CAP}`} {...pageChrome}>
          {VERIFICATION_WORDS.latest_result}
        </span>
      </span>
    </div>
  );
}

function Statement({
  context,
  onPress,
  onPressChecks,
  presses,
  statement,
  statementNames,
  tabIndexFor,
}: {
  context: boolean;
  onPress: (row: string, pressed: boolean | undefined) => void;
  onPressChecks: (row: HTMLElement) => void;
  presses: ReadonlyMap<string, boolean>;
  statement: DrawnStatement;
  statementNames: ReadonlyMap<string, string>;
  tabIndexFor: (id: string) => 0 | -1;
}): ReactNode {
  const node = statement.node;
  const failing = statement.state === "not_met" || node.gaps.includes("no_check");
  return (
    <div
      aria-expanded={statement.checks.length === 0 ? undefined : true}
      aria-level={1}
      className={`grid ${STATEMENT_COLUMNS} ${ROW} border-l-4 ${failing ? "border-l-page-failed" : "border-l-page-statement"}`}
      data-node-context={context ? "" : undefined}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-statement-state={statement.state}
      data-verification-card=""
      data-verification-row={node.id}
      role="treeitem"
      tabIndex={tabIndexFor(node.id)}
    >
      {/* biome-ignore lint/a11y/noStaticElementInteractions lint/a11y/useKeyWithClickEvents: a
          pointer's way to what Enter on the statement's row does; the cell is no control of its
          own. */}
      <div
        className={`flex min-w-0 flex-col ${CELL}`}
        onClick={(event) => {
          if (pressIsOwn(event)) return;
          const row = event.currentTarget.closest<HTMLElement>(TREE_ROW);
          if (row !== null) onPressChecks(row);
        }}
      >
        <p
          className={`mb-0.5 flex items-center gap-1.5 text-xs leading-5 font-semibold ${STATEMENT_TONES[statement.state]}`}
        >
          <NodeGlyph
            className="size-3.5 shrink-0"
            token={GLYPH_TOKENS.statements[statement.state]}
          />
          <span data-statement-state={statement.state} {...pageChrome}>
            {VERIFICATION_WORDS.states[statement.state]}
          </span>
        </p>
        <CutWords
          className={`min-w-0 text-[15px] leading-6 ${pageWordsText}`}
          tabStops
          whole={false}
        >
          <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
        </CutWords>
        {node.parentLine === undefined ? null : (
          <NodeParentLine line={node.parentLine} spaced tabStops />
        )}
        <Gaps node={node} />
      </div>
      <div className="flex min-w-0 flex-col">
        {statement.checks.length === 0 ? null : (
          // biome-ignore lint/a11y/useSemanticElements: a treeitem owns its child rows through a group, and a fieldset groups form fields.
          <div className="flex min-w-0 flex-col" role="group">
            {statement.checks.map((check) => {
              const row = checkRowId(node.id, check.node.id);
              return (
                <Check
                  check={check}
                  kept={statement.kept.get(check.node.id) ?? NO_KEPT_RESULTS}
                  key={check.node.id}
                  loose={false}
                  onPress={onPress}
                  pressed={presses.get(row)}
                  row={row}
                  statementNames={statementNames}
                  tabIndex={tabIndexFor(row)}
                />
              );
            })}
          </div>
        )}
        {statement.elsewhere > 0 ? (
          <p
            className={`${CELL} text-xs leading-5 break-words ${pageQuietText} ${
              statement.checks.length === 0 ? "" : `border-t ${pageLineBorder}`
            }`}
            data-verification-elsewhere=""
            {...pageChrome}
          >
            <span {...authorText}>{statement.elsewhere.toLocaleString()}</span>{" "}
            {statement.elsewhere === 1
              ? VERIFICATION_WORDS.elsewhere_one
              : VERIFICATION_WORDS.elsewhere_many}
          </p>
        ) : null}
      </div>
    </div>
  );
}

function Check({
  check,
  kept,
  loose,
  onPress,
  pressed,
  row,
  statementNames,
  tabIndex,
}: {
  check: CheckReading;
  kept: ReadonlySet<string>;
  loose: boolean;
  onPress: (row: string, pressed: boolean | undefined) => void;
  pressed: boolean | undefined;
  row: string;
  statementNames: ReadonlyMap<string, string>;
  tabIndex: 0 | -1;
}): ReactNode {
  const [focusInside, setFocusInside] = useState(false);
  const [earlierShown, setEarlierShown] = useState(false);
  const drawnAtPress = useRef<boolean | undefined>(undefined);
  const node = check.node;
  const surface = node.facts.find((fact) => fact.name === "surface")?.value ?? "";
  const opened = pressed ?? focusInside;
  const pointerPress = (event: MouseEvent<HTMLElement>) => {
    const drawn = drawnAtPress.current ?? opened;
    drawnAtPress.current = undefined;
    if (pressIsOwn(event)) return;
    onPress(row, !drawn);
  };
  const markPress = () => {
    drawnAtPress.current = opened;
  };
  const earlierDrawn = earlierShown
    ? check.earlier
    : kept.size === 0
      ? undefined
      : check.earlier.filter((result) => kept.has(result.id));
  const cells = (
    <>
      <div className={CELL}>
        {/* biome-ignore lint/a11y/noStaticElementInteractions: the words hold links that are tab
            stops of their own, so no role may make them a control that holds controls; the row's
            `aria-expanded` says what a press does. */}
        <div
          className={`flex min-w-0 items-baseline gap-2 text-sm leading-5 ${pageWordsText} ${focusVisibleRing}`}
          data-verification-check-words=""
          onClick={pointerPress}
          onKeyDown={(event: KeyboardEvent<HTMLElement>) => {
            if (event.target !== event.currentTarget) return;
            if (event.key !== "Enter" && event.key !== " ") return;
            if (event.altKey || event.ctrlKey || event.metaKey) return;
            event.preventDefault();
            onPress(row, !opened);
          }}
          onMouseDown={markPress}
          // biome-ignore lint/a11y/noNoninteractiveTabindex: a check's words are a tab stop of the view.
          tabIndex={0}
        >
          <span
            aria-hidden="true"
            className={`mt-1.5 block size-[7px] shrink-0 rounded-full ${pageKindBullet.check}`}
          />
          <div className="min-w-0 break-words" data-node-words="">
            <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
          </div>
        </div>
        {surface === "" ? null : (
          <p
            className={`mt-0.5 text-xs leading-[18px] font-semibold ${pageKindTag.check}`}
            data-check-surface=""
            {...authorText}
          >
            {surface}
          </p>
        )}
        <AlsoUnder chips={node.alsoUnder} names={statementNames} />
        <Gaps node={node} />
        {opened ? (
          <div className="mt-1 min-w-0" data-node-body="">
            <NodeFacts facts={node.facts} tabStops />
          </div>
        ) : null}
      </div>
      {/* biome-ignore lint/a11y/noStaticElementInteractions lint/a11y/useKeyWithClickEvents: a
          pointer's way to the press the check's words take by Enter or Space; the cell is no
          control of its own. */}
      <div className={CELL} onClick={pointerPress} onMouseDown={markPress}>
        {check.state === undefined ? null : (
          <p
            className={`flex items-center gap-1.5 text-xs leading-5 font-semibold ${checkTone(check.state)}`}
          >
            <NodeGlyph
              className="size-3.5 shrink-0"
              token={GLYPH_TOKENS.states.check[check.state]}
            />
            <span data-node-state={check.state} {...pageChrome}>
              {NODE_STATE_WORDS.check[check.state]}
            </span>
          </p>
        )}
        {check.latest === undefined ? null : (
          <LatestResult
            opened={opened}
            result={check.latest}
            stands={check.standsOn === check.latest.id}
          />
        )}
        {check.earlier.length === 0 ? null : (
          <button
            aria-expanded={earlierShown}
            className={`dispatch-inline-link mt-1 text-xs leading-5 font-medium underline decoration-page-hair underline-offset-[3px] ${pageQuietText}`}
            data-verification-earlier=""
            onClick={() => setEarlierShown(!earlierShown)}
            onMouseDown={(event) => event.preventDefault()}
            type="button"
            {...pageChrome}
          >
            <span {...authorText}>{check.earlier.length.toLocaleString()}</span>{" "}
            {check.earlier.length === 1
              ? VERIFICATION_WORDS.earlier_one
              : VERIFICATION_WORDS.earlier_many}
          </button>
        )}
        {earlierDrawn?.map((result) => (
          <LatestResult
            key={result.id}
            opened={opened}
            result={result}
            stands={check.standsOn === result.id}
          />
        ))}
      </div>
    </>
  );
  return (
    <div
      aria-expanded={opened}
      aria-level={loose ? 1 : 2}
      className={
        loose
          ? `grid ${STATEMENT_COLUMNS} ${ROW}`
          : `${CHECK_COLUMNS} border-t first:border-t-0 ${pageLineBorder}`
      }
      data-node-id={node.id}
      data-node-row=""
      data-node-state={check.state}
      data-node-type={node.type}
      data-verification-check=""
      data-verification-loose={loose ? "" : undefined}
      data-verification-row={row}
      onBlur={(event) => {
        const to = event.relatedTarget;
        if (to instanceof Node && event.currentTarget.contains(to)) return;
        setFocusInside(false);
        if (pressed === false) onPress(row, undefined);
      }}
      onFocus={() => setFocusInside(true)}
      role="treeitem"
      tabIndex={tabIndex}
    >
      {loose ? <div className={`${CHECK_COLUMNS} min-[761px]:col-start-2`}>{cells}</div> : cells}
    </div>
  );
}

function LatestResult({
  opened,
  result,
  stands,
}: {
  opened: boolean;
  result: TreeNode;
  stands: boolean;
}): ReactNode {
  return (
    <div
      className="mt-1 min-w-0"
      data-node-id={result.id}
      data-node-type={result.type}
      data-result-stands={stands ? "" : undefined}
      data-verification-result=""
    >
      <p className={`min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}>
        {stands ? (
          <>
            <span className={`font-semibold ${pageInkText}`} {...pageChrome}>
              {VERIFICATION_WORDS.stands}
            </span>
            <span {...pageChrome}> · </span>
          </>
        ) : null}
        <Author actor={result.author} />
        {result.at === undefined ? null : (
          <>
            <span {...pageChrome}> · </span>
            <span className="whitespace-nowrap" data-node-time="" {...authorText}>
              {shortDay(result.at)}
            </span>
          </>
        )}
      </p>
      {result.text === "" ? null : (
        <div
          className={`mt-0.5 min-w-0 text-sm leading-5 break-words ${pageWordsText}`}
          data-node-words=""
        >
          <RowText markdown={result.text} tabStops tree={result.tree} />
        </div>
      )}
      {opened ? (
        <div className={RESULT_FACTS} data-node-body="">
          <NodeFacts facts={result.facts.filter((fact) => fact.name !== "commit")} tabStops />
        </div>
      ) : null}
    </div>
  );
}

function Author({ actor }: { actor: Actor | undefined }): ReactNode {
  const agentText = useAgentText(actor);
  const kind = authorKind(actor);
  const name = agentText.author(actor);
  return (
    <span className="inline-flex min-w-0 items-center gap-1" data-node-author="">
      <NodeGlyph className="size-3 shrink-0" token={GLYPH_TOKENS.authors[kind]} />
      <span className="min-w-0 break-words" {...(actor === undefined ? pageChrome : authorText)}>
        {actor === undefined
          ? CONTROL_LABELS.unknown_author
          : kind === "agent"
            ? agentRoleWord(name)
            : name}
      </span>
    </span>
  );
}

function AlsoUnder({
  chips,
  names,
}: {
  chips: readonly NodeChip[];
  names: ReadonlyMap<string, string>;
}): ReactNode {
  const named = chips.flatMap((chip) => {
    const words = names.get(chip.ref) ?? "";
    return words === "" ? [] : [{ ref: chip.ref, words }];
  });
  if (named.length === 0) return null;
  return (
    <p
      className={`mt-0.5 min-w-0 text-xs leading-[18px] [overflow-wrap:anywhere] ${pageQuietText}`}
      data-node-trail=""
    >
      <span {...pageChrome}>{CONTROL_LABELS.also_under} </span>
      {named.map((chip, place) => (
        <span data-node-chip="" key={chip.ref}>
          {place === 0 ? null : <span {...pageChrome}>, </span>}
          <span {...authorText}>{chip.words}</span>
        </span>
      ))}
    </p>
  );
}

function Gaps({ node }: { node: TreeNode }): ReactNode {
  if (node.gaps.length === 0) return null;
  return (
    <>
      {node.gaps.map((gap) => (
        <p
          className={`mt-1 min-w-0 text-xs leading-[18px] font-semibold ${pageFailedText}`}
          data-gap=""
          data-gap-kind={gap}
          key={gap}
          {...pageChrome}
        >
          {GAP_LINES[gap]}
        </p>
      ))}
    </>
  );
}

function OtherRow({ node, tabIndex }: { node: TreeNode; tabIndex: 0 | -1 }): ReactNode {
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  return (
    <div
      aria-level={1}
      className={`${CELL} ${ROW}`}
      data-node-id={node.id}
      data-node-row=""
      data-node-type={node.type}
      data-verification-other=""
      data-verification-row={node.id}
      role="treeitem"
      tabIndex={tabIndex}
    >
      <p className={`text-xs leading-5 ${pageQuietText}`}>
        <span {...pageChrome}>{NODE_TYPE_NAMES[node.type]}</span>
        <EditedMark at={node.editedAt} marks={NODE_EDITED_MARKS} />
      </p>
      <div className={`min-w-0 text-[15px] leading-6 ${pageWordsText}`} data-node-words="">
        {deleted === null ? (
          <RowText markdown={node.text} source={node.source} tabStops tree={node.tree} />
        ) : (
          <p className="break-words" {...authorText}>
            <DeletedLine deleted={deleted} />
          </p>
        )}
      </div>
      {node.parentLine === undefined ? null : (
        <NodeParentLine line={node.parentLine} spaced tabStops />
      )}
    </div>
  );
}
