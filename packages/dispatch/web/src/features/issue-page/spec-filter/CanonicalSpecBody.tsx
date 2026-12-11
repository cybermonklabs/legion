import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { useAgentText } from "../../refs/AgentName";
import { buildIssuePath } from "../../refs/page-routes";
import { criterionNodeAuthor } from "../criteria-view/criteria-model";
import { NodeMarks, SharedNodeRow } from "../NodeRow";
import { shortDay } from "../node-time";
import type { OutlineSource } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, EMPTY_STATE_LINES, NODE_STATE_WORDS, SPEC_WORDS } from "../page-words";
import { RowText, withoutDirectiveLines } from "../RowText";
import { moveToRow } from "../useTreeKeymap";
import { projectSpecItems } from "./spec-items";

/** Spec's existing canonical model supplies every statement, criterion and shaping decision.
 * This renderer reads no legacy coverage, block or kind endpoint and mounts no document editor. */
export function CanonicalSpecBody({
  addressActs,
  allocatedFrameWidthPx,
  onAddressDrawn,
  reveal,
  source,
}: {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly allocatedFrameWidthPx: number;
  readonly onAddressDrawn: (drawn: boolean) => void;
  readonly reveal?: string;
  readonly source: OutlineSource;
}): ReactNode {
  const model = useMemo(() => projectSpecItems(source), [source]);
  const names = useAgentText();
  const tree = useRef<HTMLDivElement>(null);
  const landed = useRef<string | undefined>(undefined);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const first = model.items[0]?.nodeId;
  const tabStop = focused ?? (model.items.some((item) => item.nodeId === reveal) ? reveal : first);
  useLayoutEffect(() => {
    if (reveal === undefined) return;
    const row = [...(tree.current?.querySelectorAll<HTMLElement>("[data-node-row]") ?? [])].find(
      (element) => element.dataset.nodeId === reveal
    );
    if (row === undefined) {
      if (source.nextCursor === null) onAddressDrawn(false);
      return;
    }
    onAddressDrawn(true);
    if (landed.current === reveal) return;
    landed.current = reveal;
    if (addressActs?.current?.signal.aborted !== true) moveToRow(row);
  }, [addressActs, onAddressDrawn, reveal, source]);
  const keys = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.defaultPrevented || event.altKey || event.ctrlKey || event.metaKey) return;
    if (!(event.target instanceof HTMLElement) || !event.target.matches("[data-node-row]")) return;
    const rows = [...event.currentTarget.querySelectorAll<HTMLElement>("[data-node-row]")];
    const at = rows.indexOf(event.target);
    const to =
      event.key === "ArrowDown" || event.key === "j"
        ? rows[Math.min(at + 1, rows.length - 1)]
        : event.key === "ArrowUp" || event.key === "k"
          ? rows[Math.max(at - 1, 0)]
          : event.key === "Home"
            ? rows[0]
            : event.key === "End"
              ? rows.at(-1)
              : undefined;
    if (to === undefined) return;
    event.preventDefault();
    moveToRow(to);
  };
  return (
    <div
      aria-label={CONTROL_LABELS.tree}
      className="flex min-w-0 flex-col"
      data-spec-body=""
      onKeyDown={keys}
      ref={tree}
      role="tree"
      tabIndex={-1}
    >
      {model.items.length === 0 && source.nextCursor === null ? (
        <p {...pageChrome}>{EMPTY_STATE_LINES.spec}</p>
      ) : null}
      {model.items.map((item) => {
        const author = criterionNodeAuthor(item.node);
        return (
          <div
            className="grid min-w-0 grid-cols-1 gap-x-6 min-[901px]:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]"
            data-spec-item=""
            key={item.nodeId}
            role="none"
          >
            <div className="min-w-0 pb-4" data-spec-because="" role="none">
              {item.decisions.map((decision) => {
                const node = source.nodes.get(decision.nodeId);
                const ask = node?.ask;
                const answer =
                  decision.kind === "ask" &&
                  ask !== null &&
                  typeof ask === "object" &&
                  "answer" in ask
                    ? ask.answer
                    : undefined;
                return (
                  <div className="min-w-0" data-spec-decision="" key={decision.nodeId}>
                    <p className="text-xs" {...pageChrome}>
                      {SPEC_WORDS.decided_by}
                    </p>
                    <p {...authorText}>{names.author(decision.by)}</p>
                    <div data-spec-source="">
                      <RowText
                        markdown={withoutDirectiveLines(
                          typeof answer === "string" ? answer : (node?.text ?? decision.line)
                        )}
                      />
                      <Link
                        to={buildIssuePath({
                          key: source.pages[0]?.issue ?? "",
                          kind: "graph",
                          node: decision.nodeId,
                        })}
                        {...pageChrome}
                      >
                        {SPEC_WORDS.whole_decision}
                      </Link>
                    </div>
                    {decision.replaced ? (
                      <span {...pageChrome}>{NODE_STATE_WORDS.decision.replaced}</span>
                    ) : null}
                    <NodeMarks marks={decision.marks} place="state-line" />
                  </div>
                );
              })}
              {item.decisions.length === 0 && item.unresolved.length === 0 ? (
                <p {...pageChrome}>{EMPTY_STATE_LINES.spec_no_decision_one}</p>
              ) : null}
            </div>
            <SharedNodeRow
              allocatedFrameWidthPx={allocatedFrameWidthPx}
              attribution={
                <>
                  <span data-node-author="" {...authorText}>
                    {names.author(author)}
                  </span>
                  {item.node.made_at === null ? null : (
                    <time dateTime={item.node.made_at} {...authorText}>
                      {shortDay(item.node.made_at)}
                    </time>
                  )}
                </>
              }
              focused={focused === item.nodeId}
              issueKey={item.node.issue ?? source.pages[0]?.issue}
              kind={item.kindMark}
              level={1}
              marks={item.marks}
              nodeId={item.nodeId}
              nodeType={item.kind}
              onFocus={() => setFocused(item.nodeId)}
              parentId={item.node.parent?.id ?? null}
              state={item.node.state}
              tabStop={tabStop === item.nodeId}
              visibility={item.node.visibility}
              words={<RowText markdown={withoutDirectiveLines(item.node.text)} />}
            />
          </div>
        );
      })}
    </div>
  );
}
