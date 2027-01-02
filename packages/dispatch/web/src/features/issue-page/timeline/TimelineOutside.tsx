import type { TimelineOutput } from "@legion/contracts/dispatch-api-v2";
import { Fragment, type ReactNode } from "react";
import { Link } from "react-router-dom";
import { safeExternalHref } from "../../../lib/external-href";
import { focusVisibleRing } from "../../../theme/shell-classes";
import { AgentName } from "../../refs/AgentName";
import { parseDispatchReference, referenceHref } from "../../refs/routes";
import { pageChrome } from "../page-marks";
import { spanStyle } from "../plan-filter/GanttTimeMarks";
import {
  FACTS,
  Folded,
  type Frame,
  OUTSIDE_LOOK,
  outputName,
  type RowParts,
  RunMark,
} from "./TimelineRows";
import { runLanes } from "./timeline-arithmetic";
import { OUTSIDE_WORDS, type OutsideAgent, type OutsideSpan, outputsIn } from "./timeline-outside";

export const OUTSIDE_KEY = { look: OUTSIDE_LOOK, words: OUTSIDE_WORDS.key } as const;

function spanWords(span: OutsideSpan, frame: Frame): string {
  return OUTSIDE_WORDS.span(span.writes, frame.when(span.from), frame.when(span.to));
}

function OutputLink({ frame, output }: { frame: Frame; output: TimelineOutput }): ReactNode {
  const name = outputName(output, frame);
  const look = `underline ${focusVisibleRing}`;
  if (output.kind === "document") {
    const route = parseDispatchReference(output.ref);
    const href = route === undefined ? undefined : referenceHref(route);
    return href === undefined ? (
      name
    ) : (
      <Link className={look} tabIndex={-1} to={href}>
        {name}
      </Link>
    );
  }
  const href = safeExternalHref(output.url);
  return href === null ? (
    name
  ) : (
    <a className={look} href={href} rel="noreferrer" tabIndex={-1} target="_blank">
      {name}
    </a>
  );
}

function SpanLine({
  frame,
  outputs,
  span,
}: {
  frame: Frame;
  outputs: readonly TimelineOutput[];
  span: OutsideSpan;
}): ReactNode {
  const made = outputsIn(span, outputs);
  return (
    <li>
      <span className="block truncate" {...pageChrome}>
        {spanWords(span, frame)}
      </span>
      {made.length === 0 ? null : (
        <span className="block truncate" data-timeline-made="">
          <span {...pageChrome}>{OUTSIDE_WORDS.in_span}</span>
          {made.map((output, index) => (
            <Fragment key={output.kind === "document" ? `d ${output.ref}` : `p ${output.url}`}>
              {index === 0 ? null : " · "}
              <OutputLink frame={frame} output={output} />
            </Fragment>
          ))}
        </span>
      )}
    </li>
  );
}

/** The row of an agent outside Legion, in the parts of a task's row: its name, its spans, their details. */
export function outsideParts({
  agent,
  detailed,
  frame,
  outputs,
}: {
  agent: OutsideAgent;
  detailed: boolean;
  frame: Frame;
  outputs: readonly TimelineOutput[];
}): RowParts {
  const lanes = runLanes(agent.spans);
  const writes = agent.spans.reduce((total, span) => total + span.writes, 0);
  return {
    details: detailed ? (
      <div className={`mt-1 ${FACTS}`} data-timeline-detail="" data-timeline-open="">
        <span className="block" {...pageChrome}>
          {OUTSIDE_WORDS.spans_all}
        </span>
        <ul className="m-0 list-none p-0" data-timeline-spans="">
          <Folded items={agent.spans} more={OUTSIDE_WORDS.more_spans}>
            {(span) => <SpanLine frame={frame} key={span.from} outputs={outputs} span={span} />}
          </Folded>
        </ul>
      </div>
    ) : null,
    facts: (
      <span className={`${FACTS} truncate`} data-timeline-facts="" {...pageChrome}>
        {OUTSIDE_WORDS.facts(writes, agent.spans.length)}
      </span>
    ),
    label: (
      <span className="font-semibold" data-timeline-name="">
        <AgentName sessionId={agent.session} storedTitle={agent.title} tabIndex={-1} />
      </span>
    ),
    track: (
      <span className="absolute inset-0 block" data-timeline-track="">
        {agent.spans.map((span, index) => {
          const id = `outside ${agent.session} ${span.from}`;
          return (
            <RunMark
              key={id}
              lane={lanes[index] ?? { lane: 0, lanes: 1 }}
              look={OUTSIDE_LOOK}
              marks={{ "data-timeline-run": id }}
              name={spanWords(span, frame)}
              style={spanStyle(frame.axis, span)}
            />
          );
        })}
      </span>
    ),
  };
}

/** The counts line's outside words where the issue has nothing else to draw. */
export function OutsideWords({ words }: { words: readonly string[] }): ReactNode {
  return words.length === 0 ? null : (
    <p className="m-0 text-sm" data-timeline-counts="" {...pageChrome}>
      {words.join(" ")}
    </p>
  );
}
