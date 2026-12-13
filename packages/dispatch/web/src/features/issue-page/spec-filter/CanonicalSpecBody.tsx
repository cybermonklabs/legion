import {
  Fragment,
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
import {
  ChildPlanTaskRow,
  CriterionRow,
  ReadingRow,
  type ReadingRowProps,
} from "../criteria-view/CriterionRows";
import {
  criterionNodeAuthor,
  projectChildPlanTasks,
  projectCriteria,
  projectReadings,
} from "../criteria-view/criteria-model";
import { WriteCriterionBox } from "../criteria-view/WriteCriterionBox";
import { CanonicalLenses, useCanonicalLensControls } from "../lenses-view/CanonicalLenses";
import { canonicalNodeAddress } from "../lenses-view/canonical-lenses";
import { LensControl } from "../lenses-view/LensControl";
import { NodeMarks, SharedNodeRow } from "../NodeRow";
import { shortDay } from "../node-time";
import { neutralKindMark, resolveNodeMarks } from "../outline/node-marks";
import type { OutlineNode, OutlineSource } from "../outline/outline-source";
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
  ownerMode = "document",
  reveal,
  source,
}: {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly allocatedFrameWidthPx: number;
  readonly onAddressDrawn: (drawn: boolean) => void;
  readonly ownerMode?: "document" | "node";
  readonly reveal?: string;
  readonly source: OutlineSource;
}): ReactNode {
  const model = useMemo(() => projectSpecItems(source), [source]);
  const issueKey = source.pages[0]?.issue ?? "";
  const lenses = useCanonicalLensControls(issueKey, "spec");
  const criteria = useMemo(() => projectCriteria(source), [source]);
  const readings = useMemo(() => projectReadings(source, "spec"), [source]);
  const childTasks = useMemo(() => projectChildPlanTasks(source, { view: "graph" }), [source]);
  const nestedStatements = new Set(
    criteria.flatMap((criterion) => criterion.statements.map((statement) => statement.nodeId))
  );
  const detachedReadings = useMemo(() => {
    const decisions = new Set(
      model.items.flatMap((item) => item.decisions.map((decision) => decision.nodeId))
    );
    return readings.filter((reading) => !decisions.has(reading.parentId ?? ""));
  }, [model, readings]);
  const names = useAgentText(source);
  const tree = useRef<HTMLDivElement>(null);
  const landed = useRef<string | undefined>(undefined);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const first = model.items[0]?.nodeId ?? detachedReadings[0]?.nodeId;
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
  const drawReading = (reading: ReadingRowProps["item"], level = 2): ReactNode => (
    <Fragment key={reading.placementKey}>
      <ReadingRow
        actions={
          <LensControl
            {...lenses}
            target={{ ...reading.node, address: canonicalNodeAddress(reading.node) }}
          />
        }
        allocatedFrameWidthPx={allocatedFrameWidthPx}
        focused={focused === reading.nodeId}
        item={reading}
        level={level}
        onFocus={() => setFocused(reading.nodeId)}
        renderText={(held) => <RowText markdown={withoutDirectiveLines(held.text)} />}
        tabStop={tabStop === reading.nodeId}
      />
      <CanonicalLenses controls={lenses} level={level} node={reading.node} source={source} />
    </Fragment>
  );
  const drawNode = (
    node: OutlineNode,
    level = 1,
    above: ReadonlySet<string> = new Set()
  ): ReactNode => {
    if (above.has(node.id)) return null;
    const criterion = criteria.find((item) => item.nodeId === node.id);
    const author = criterionNodeAuthor(node);
    const producer = node.parent === null ? undefined : source.nodes.get(node.parent.id);
    const frame = {
      actions: (
        <>
          <LensControl {...lenses} target={{ ...node, address: canonicalNodeAddress(node) }} />
          {producer === undefined ? null : (
            <WriteCriterionBox
              focused={focused === node.id}
              issueKey={issueKey}
              ownerMode={ownerMode}
              target={producer}
              targetIssue={producer.issue ?? issueKey}
              transport={undefined}
            />
          )}
        </>
      ),
      allocatedFrameWidthPx,
      focused: focused === node.id,
      level,
      onFocus: () => setFocused(node.id),
      tabStop: tabStop === node.id,
    };
    return (
      <Fragment key={node.id}>
        {criterion === undefined ? (
          <SharedNodeRow
            {...frame}
            attribution={
              <>
                <span data-node-author="" {...authorText}>
                  {names.author(author)}
                </span>
                {node.made_at === null ? null : (
                  <time dateTime={node.made_at} {...authorText}>
                    {shortDay(node.made_at)}
                  </time>
                )}
              </>
            }
            issueKey={node.issue ?? issueKey}
            kind={neutralKindMark("requirement")}
            marks={resolveNodeMarks(node.state, node.visibility)}
            nodeId={node.id}
            nodeType="requirement"
            parentId={node.parent?.id ?? null}
            state={node.state}
            visibility={node.visibility}
            words={<RowText markdown={withoutDirectiveLines(node.text)} />}
          />
        ) : (
          <CriterionRow
            {...frame}
            item={criterion}
            renderText={(held) => <RowText markdown={withoutDirectiveLines(held.text)} />}
          >
            {criterion.statements.map((statement) =>
              drawNode(statement.node, level + 1, new Set([...above, node.id]))
            )}
          </CriterionRow>
        )}
        <CanonicalLenses controls={lenses} level={level} node={node} source={source} />
        {childTasks
          .filter((task) => task.parentId === node.id)
          .map((task) => (
            <Fragment key={task.placementKey}>
              <ChildPlanTaskRow
                actions={
                  <LensControl
                    {...lenses}
                    issueKey={task.issueKey}
                    target={{ ...task.node, address: canonicalNodeAddress(task.node) }}
                  />
                }
                allocatedFrameWidthPx={allocatedFrameWidthPx}
                item={task}
                level={level + 1}
                renderText={(held) => <RowText markdown={withoutDirectiveLines(held.text)} />}
              />
              <CanonicalLenses
                controls={lenses}
                level={level + 1}
                node={task.node}
                source={source}
              />
            </Fragment>
          ))}
      </Fragment>
    );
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
        if (nestedStatements.has(item.nodeId)) return null;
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
                    <div
                      data-canonical-text-surface=""
                      data-node-id={decision.nodeId}
                      data-spec-source=""
                    >
                      <div data-node-words="">
                        <RowText
                          markdown={withoutDirectiveLines(
                            typeof answer === "string" ? answer : (node?.text ?? decision.line)
                          )}
                        />
                      </div>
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
                      {node === undefined ? null : (
                        <>
                          <LensControl
                            {...lenses}
                            target={{ ...node, address: canonicalNodeAddress(node) }}
                          />
                          <CanonicalLenses controls={lenses} node={node} source={source} />
                        </>
                      )}
                    </div>
                    {decision.replaced ? (
                      <span {...pageChrome}>{NODE_STATE_WORDS.decision.replaced}</span>
                    ) : null}
                    <NodeMarks marks={decision.marks} place="state-line" />
                    {readings
                      .filter((reading) => reading.parentId === decision.nodeId)
                      .map((reading) => drawReading(reading))}
                  </div>
                );
              })}
              {item.decisions.length === 0 && item.unresolved.length === 0 ? (
                <p {...pageChrome}>{EMPTY_STATE_LINES.spec_no_decision_one}</p>
              ) : null}
            </div>
            <div className="min-w-0" role="none">
              {drawNode(item.node)}
            </div>
          </div>
        );
      })}
      {detachedReadings.map((reading) => drawReading(reading, 1))}
    </div>
  );
}
