import { PaletteScope, TextButton } from "@legion/design/ui";
import { type ReactNode, useId, useMemo } from "react";
import { useNavigate } from "react-router-dom";

import type { DisplayTree } from "../../api/types";
import { pageInkBg, pageStateText } from "../../theme/classes";
import { pageInkText, pageLineBorder, pageMutedText } from "../../theme/shell-classes";
import { wordsOf } from "../refs/tree-fragment";
import { drawnLine, firstLineOf, firstSentenceLength, LEADING_LABEL } from "./first-line";
import { presetPath } from "./issue-address";
import { isCheck, type TreeNode } from "./issue-tree";
import { NodeGlyph } from "./NodeGlyph";
import { type LineNames, referenceStandIns } from "./one-line";
import { authorText, pageChrome } from "./page-structure";
import {
  type CheckState,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  FILTER_SIGNAL_WORDS,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  type NodeState,
  VERIFICATION_WORDS,
} from "./page-words";
import { filterSignals, type PresetSignal, presetView } from "./presets";
import { CAP, queryTyped } from "./verification-filter/VerificationFilterBody";

const LABELS = [
  CONTROL_LABELS.in_short_what,
  CONTROL_LABELS.in_short_why,
  CONTROL_LABELS.in_short_done,
] as const;

const CHECK_STATES = Object.keys(NODE_STATE_WORDS.check) as CheckState[];

export interface BriefCounts {
  readonly checks:
    | {
        readonly count: number;
        readonly states: readonly { readonly count: number; readonly state: CheckState }[];
      }
    | undefined;
  readonly plan: PresetSignal | undefined;
}

export function briefCounts(
  reads: { namesHeld: boolean; readsHeld: boolean; root: TreeNode },
  query: string
): BriefCounts | undefined {
  const { namesHeld, readsHeld, root } = reads;
  const filtered = queryTyped(query);
  if (!readsHeld || (filtered && !namesHeld)) return undefined;
  const inState = new Map<NodeState, number>();
  const seen = new Set<string>();
  const walk = (node: TreeNode): void => {
    const { state } = node;
    if (state !== undefined && isCheck(node) && !seen.has(node.id)) {
      seen.add(node.id);
      inState.set(state, (inState.get(state) ?? 0) + 1);
    }
    for (const child of node.children) walk(child);
  };
  walk(presetView(root, "verification", query).root);
  const { plan } = filterSignals(root, query);
  return {
    checks:
      seen.size === 0 && !filtered
        ? undefined
        : {
            count: seen.size,
            states: CHECK_STATES.flatMap((state) => {
              const count = inState.get(state) ?? 0;
              return count === 0 ? [] : [{ count, state }];
            }),
          },
    plan: plan.count === 0 && !filtered ? undefined : plan,
  };
}

export function IssueThreeThings({
  counts,
  issueKey,
  lineNames,
  look,
  summary,
}: {
  counts: BriefCounts | undefined;
  issueKey: string;
  lineNames: LineNames;
  look: "contents" | "spec";
  summary: TreeNode | undefined;
}): ReactNode {
  const tree = summary?.tree;
  const sentences = useMemo(
    () => (tree === undefined ? [] : summarySentences(tree, lineNames)),
    [lineNames, tree]
  );
  const spec = look === "spec";
  return (
    <section
      className={`flex min-w-0 shrink-0 flex-col ${
        spec ? "mb-4" : `border-b ${pageLineBorder} px-3 pt-3 pb-2`
      }`}
      data-testid="issue-three-things"
    >
      <h2 className={CAP} {...pageChrome}>
        {CONTROL_LABELS.in_short}
      </h2>
      {sentences.length > 0 ? (
        <ul className="mt-1 mb-2 flex min-w-0 flex-col gap-1">
          {sentences.map((sentence, index) => (
            <li
              className={`relative break-words ${pageInkText} ${
                spec ? "pl-4 text-sm leading-prose" : "pl-3 text-sm"
              }`}
              // biome-ignore lint/suspicious/noArrayIndexKey: a summary may say one sentence twice, and its place is what tells the two apart.
              key={`${index}:${sentence}`}
            >
              {}
              {spec && index > 0 ? null : (
                <span
                  aria-hidden="true"
                  className={`absolute rounded-full ${pageInkBg} ${
                    spec ? "top-2 left-0.5 size-[7px]" : "top-2 left-px size-1"
                  }`}
                />
              )}
              <span className="font-semibold" {...pageChrome}>
                {LABELS[index]}
              </span>{" "}
              <span {...authorText}>{sentence}</span>
            </li>
          ))}
        </ul>
      ) : null}
      <div className="mt-2 grid gap-2">
        <BriefRow filter="plan" issueKey={issueKey} label={CONTROL_LABELS.in_short_how}>
          {counts === undefined ? undefined : <PlanCount plan={counts.plan} />}
        </BriefRow>
        <BriefRow filter="verification" issueKey={issueKey} label={CONTROL_LABELS.in_short_shown}>
          {counts === undefined ? undefined : <CheckCounts checks={counts.checks} />}
        </BriefRow>
      </div>
    </section>
  );
}

function BriefRow({
  children,
  filter,
  issueKey,
  label,
}: {
  children: ReactNode | undefined;
  filter: "plan" | "verification";
  issueKey: string;
  label: string;
}): ReactNode {
  const id = useId();
  const navigate = useNavigate();
  return (
    <PaletteScope name="page">
      <span className={`group flex min-w-0 text-xs any-pointer-coarse:min-h-11 ${pageMutedText}`}>
        <TextButton
          aria-describedby={children === undefined ? undefined : `${id}-counts`}
          aria-labelledby={`${id}-label`}
          data-brief-row={filter}
          onClick={() => navigate(presetPath(issueKey, filter))}
          onMouseDown={(event) => event.preventDefault()}
          tone="inherit"
          wrap
        >
          <span
            className={`block text-sm font-semibold underline decoration-page-hair underline-offset-[3px] group-hover:decoration-page-ink group-has-focus-visible:decoration-page-ink ${pageInkText}`}
            id={`${id}-label`}
            {...pageChrome}
          >
            {label}
          </span>
          {children === undefined ? null : (
            <span className="block min-w-0" data-brief-counts="" id={`${id}-counts`}>
              {children}
            </span>
          )}
        </TextButton>
      </span>
    </PaletteScope>
  );
}

function PlanCount({ plan }: { plan: PresetSignal | undefined }): ReactNode {
  if (plan === undefined) return <span {...pageChrome}>{EMPTY_STATE_LINES.plan}</span>;
  return (
    <>
      <span {...authorText}>{plan.count}</span>
      {plan.unit === undefined ? null : (
        <span {...pageChrome}> {FILTER_SIGNAL_WORDS[plan.unit]}</span>
      )}
    </>
  );
}

function stateTone(state: CheckState): string {
  if (state === "passed") return pageStateText.passed;
  return state === "failed" ? pageStateText.failed : pageStateText.quiet;
}

function CheckCounts({ checks }: { checks: BriefCounts["checks"] }): ReactNode {
  if (checks === undefined) return <span {...pageChrome}>{EMPTY_STATE_LINES.verification}</span>;
  return (
    <span className="flex flex-wrap items-center gap-x-3 gap-y-1">
      <span data-brief-total="">
        <ChecksNumber count={checks.count} />
      </span>
      {checks.states.map(({ count, state }) => (
        <span className="inline-flex items-center gap-1" data-brief-state={state} key={state}>
          <NodeGlyph
            className={`size-3 shrink-0 ${stateTone(state)}`}
            token={GLYPH_TOKENS.states.check[state]}
          />
          <span {...authorText}>{count}</span>{" "}
          <span {...pageChrome}>{NODE_STATE_WORDS.check[state]}</span>
        </span>
      ))}
    </span>
  );
}

export function ChecksNumber({ count }: { count: number }): ReactNode {
  return (
    <>
      <span {...authorText}>{count}</span>
      <span {...pageChrome}>
        {" "}
        {count === 1 ? VERIFICATION_WORDS.check_one : VERIFICATION_WORDS.check_many}
      </span>
    </>
  );
}

const BULLETS = 3;

function sentencesOf(words: string): string[] {
  const sentences: string[] = [];
  let rest = words;
  while (rest !== "") {
    const length = firstSentenceLength(rest) ?? rest.length;
    sentences.push(rest.slice(0, length));
    rest = rest.slice(length).trimStart();
  }
  return sentences;
}

function summarySentences(tree: DisplayTree, lineNames: LineNames): readonly string[] {
  const references = referenceStandIns(lineNames);
  const runs: { readonly item: boolean; readonly words: string }[] = [];
  const walk = (node: DisplayTree, inList: boolean): void => {
    const item = inList && node.type === "list_item";
    if (item || node.type === "paragraph" || node.type === "heading") {
      const words = references.standIn(wordsOf(node)).replace(/\s+/gu, " ").trim();
      if (words !== "") runs.push({ item, words });
      return;
    }
    const children: readonly DisplayTree[] = Array.isArray(node.content) ? node.content : [];
    const list = node.type === "bullet_list" || node.type === "ordered_list";
    for (const child of children) walk(child, list);
  };
  walk(tree, false);
  if (!runs.some(({ item, words }) => item || firstSentenceLength(words) !== undefined)) {
    const whole = runs.map(({ words }) => words).join(" ");
    const label = LEADING_LABEL.exec(whole)?.[0] ?? "";
    const first = firstLineOf(whole.slice(label.length));
    const line = drawnLine({ ...first, line: `${label} ${first.line}`.trim() });
    return line === "" ? [] : [references.named(line)];
  }
  return runs
    .flatMap(({ item, words }) => (item ? [words] : sentencesOf(words)))
    .slice(0, BULLETS)
    .map((sentence) => references.named(sentence));
}
